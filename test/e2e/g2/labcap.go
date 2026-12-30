/*
Copyright The DRA VoIP Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package g2

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// CaptureHoles says why labcap's capture name in dir, read with st, may
// have missed a datagram: one cut short or lost, labcap's exit other
// than 0, or a tcpdump that, as capture/NAME.json records, exited other
// than 0, was not signaled, or had kernel drops that are not 0 or
// unknown. It returns the capture's record too.
func CaptureHoles(dir, name string, st capture.Stats) (g0a.CaptureRecord, []string) {
	var why []string
	if st.Truncated != 0 || st.FragmentsDropped != 0 || st.IncompleteTail {
		why = append(why, fmt.Sprintf("the %s capture has %d datagrams cut short and %d fragments dropped, and an incomplete tail: %t",
			name, st.Truncated, st.FragmentsDropped, st.IncompleteTail))
	}
	if b, err := os.ReadFile(filepath.Join(dir, "labcap.exit")); err != nil || strings.TrimSpace(string(b)) != "0" {
		why = append(why, fmt.Sprintf("labcap's exit status is %q, not 0", strings.TrimSpace(string(b))))
	}
	var cr g0a.CaptureRecord
	if err := ReadJSON(filepath.Join(dir, "capture"), name+".json", &cr); err != nil {
		return cr, append(why, fmt.Sprintf("the %s capture's record: %v", name, g0a.MaskText(dir, err.Error())))
	}
	if s := cr.Stop; s.ExitCode != 0 || !s.Signaled || !s.DropsKnown || s.KernelDrops != 0 {
		why = append(why, fmt.Sprintf("the %s capture's tcpdump exited %d, signaled %t, with kernel drops %d, known %t",
			name, s.ExitCode, s.Signaled, s.KernelDrops, s.DropsKnown))
	}
	return cr, why
}

// backendCookie is the form of the cookies that may come to RTPengine: the
// gate's, after the ping that the relay sends on the same connection first.
// kamailioCookie is the form of Kamailio's own, which a gate replaces.
var (
	backendCookie  = regexp.MustCompile(`^(ping|[0-9a-f]{32}-[0-9]+|[0-9]+_[0-9]+)$`)
	kamailioCookie = regexp.MustCompile(`^[0-9]+_[0-9]+$`)
)

// BackendRequests returns the NG messages to block's backend port that
// worker-a's capture has, by time, and an error for each part it lacks
// and each message with a cookie of Kamailio's own.
func BackendRequests(dir, block string) (reqs []ngstream.Message, errs []error) {
	var eos v1alpha1.EndpointOwnershipList
	if err := ReadJSON(dir, "endpointownerships.json", &eos); err != nil {
		return nil, []error{err}
	}
	b, err := BlockOf(eos.Items, v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{Block: block}})
	if err != nil {
		return nil, []error{err}
	}
	segs, cut, err := capture.ReadTCP(filepath.Join(dir, "capture", "relay-worker-a.pcap"))
	if err != nil {
		errs = append(errs, err) // the other segments still count
	}
	if cut {
		errs = append(errs, errors.New("the capture of worker-a is cut inside a record"))
	}
	segs = slices.DeleteFunc(segs, func(s capture.TCP) bool { return s.Dst.Port() != uint16(b.RelayBackend.Port) })
	var ends []netip.AddrPort
	for _, s := range segs {
		if !slices.Contains(ends, s.Src) {
			ends = append(ends, s.Src)
		}
	}
	for _, src := range ends {
		segs := slices.DeleteFunc(slices.Clone(segs), func(s capture.TCP) bool { return s.Src != src })
		for len(segs) > 0 {
			// Split leaves out a segment from before the connection's start,
			// so what comes after an error is read on its own.
			n := sort.Search(len(segs), func(i int) bool { _, err := ngstream.Split(segs[:i+1], backendCookie); return err != nil })
			if n < len(segs) {
				_, err := ngstream.Split(segs[:n+1], backendCookie)
				errs = append(errs, err)
			}
			dirs, _ := ngstream.Split(segs[:n], backendCookie)
			for _, d := range dirs {
				if d.Skipped > 0 || d.Cut > 0 {
					errs = append(errs, fmt.Errorf("%d bytes from %v to %v are of no NG message", d.Skipped+d.Cut, d.Src, d.Dst))
				}
				for _, m := range d.Messages {
					if kamailioCookie.MatchString(m.Cookie) {
						errs = append(errs, fmt.Errorf("a message from %v to %v has the cookie %q, which no gate gives", d.Src, d.Dst, m.Cookie))
					}
				}
				reqs = append(reqs, d.Messages...)
			}
			segs = segs[n:]
		}
	}
	slices.SortStableFunc(reqs, func(a, b ngstream.Message) int { return a.At.Compare(b.At) })
	return reqs, errs
}
