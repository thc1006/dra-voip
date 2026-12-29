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

package g3

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// cutLacks says what is missing to show that every BYE of lab UA ua's call
// was lost until end: that by the captures in run directory call Kamailio
// sent ua one, that none reached it and that none was answered. It returns
// nothing when they show all of it.
func cutLacks(call, ua string, end time.Time) []string {
	l := lab.G0b()
	u, uerr := topology.G0b().UA(ua)
	vm, verr := l.HostOf(ua)
	cp, kerr := l.HostOf("kamailio")
	if err := errors.Join(uerr, verr, kerr); err != nil {
		return []string{err.Error()}
	}
	var lacks []string
	// The bridge drops a BYE after Kamailio's tap and before the UA's.
	if sent, _, err := tapBYE(call, cp.Name, u.IP, end); sent.IsZero() {
		if err == nil {
			err = fmt.Errorf("%s.pcap has no BYE to %s until %s", "tap-"+lab.MediaTap(cp.Name), ua, end.UTC())
		}
		lacks = append(lacks, err.Error())
	}
	got, answered, err := tapBYE(call, vm.Name, u.IP, end)
	if err != nil {
		lacks = append(lacks, err.Error())
	}
	if !got.IsZero() {
		lacks = append(lacks, fmt.Sprintf("a BYE reached %s at %s", ua, got.UTC()))
	}
	if !answered.IsZero() {
		lacks = append(lacks, fmt.Sprintf("a BYE of %s's call was answered at %s", ua, answered.UTC()))
	}
	return lacks
}

// tapBYE returns when the first BYE to the UA at ip, and the first final
// answer to a BYE from or to it, passed the tap of VM vm until end, by
// its capture in run directory call. The error says why the capture may
// lack one. g0run ends the UAs before it stops a capture, so one that it
// stopped lacks nothing later.
func tapBYE(call, vm string, ip netip.Addr, end time.Time) (bye, answer time.Time, err error) {
	base := filepath.Join(call, "capture", "tap-"+lab.MediaTap(vm))
	udps, st, err := capture.ReadUDP(base + ".pcap")
	if err != nil {
		return bye, answer, err
	}
	var last time.Time
	for _, p := range udps {
		if p.Src.Addr() != ip && p.Dst.Addr() != ip {
			continue
		}
		if p.At.After(last) {
			last = p.At
		}
		if p.At.After(end) {
			continue
		}
		if bye.IsZero() && p.Dst.Addr() == ip && bytes.HasPrefix(p.Payload, []byte("BYE ")) {
			bye = p.At
		}
		if m, err := sipmsg.Parse(p.Payload); err == nil && answer.IsZero() && m.CSeqMethod == "BYE" && m.Status >= 200 {
			answer = p.At
		}
	}
	var record g0a.CaptureRecord
	if err := readJSON(base+".json", &record); err != nil {
		return bye, answer, err
	}
	switch stop := record.Stop; {
	case last.IsZero():
		err = fmt.Errorf("%s.pcap has no packet of %s", base, ip)
	case last.Before(end) && (st.IncompleteTail || !stop.Signaled):
		err = fmt.Errorf("%s.pcap broke off at %s, before %s", base, last.UTC(), end.UTC())
	case st.Truncated > 0 || st.FragmentsDropped > 0:
		err = fmt.Errorf("%s.pcap has %d packets cut short and %d fragments left over", base, st.Truncated, st.FragmentsDropped)
	case !stop.DropsKnown || stop.KernelDrops > 0:
		err = fmt.Errorf("%s.pcap may lack packets: tcpdump's drops are %d, known: %v", base, stop.KernelDrops, stop.DropsKnown)
	}
	return bye, answer, err
}
