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

package g0b

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"slices"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/srtp"
)

// srtpJudgment judges, in the run r of F05 in dir, that every leg had an
// SDES key. files are those that r does not list yet.
func srtpJudgment(dir string, r runjson.Run, files []runjson.File) runjson.Judgment {
	j := runjson.Judgment{ID: "path-srtp", Kind: "path", Result: "holds"}
	if len(r.Captures) > 0 {
		j.EvidenceFrom, j.EvidenceTo = &r.Captures[0].Start, &r.Captures[0].End
	}
	s := srtpCheck{dir: dir, r: r, files: files}
	s.check()
	j.Evidence = s.used
	for _, why := range s.voids {
		j.Result = "void"
		j.Reasons = append(j.Reasons, runjson.Reason(judge.ObservationInput.Reason(g0a.MaskText(dir, why.Error()))))
	}
	for _, why := range s.fails {
		j.Result = "fail"
		j.Reasons = append(j.Reasons, runjson.Reason("content/path-srtp: "+why.Error()))
	}
	return j
}

// srtpCheck is what check finds in the run r in dir, and what it read.
type srtpCheck struct {
	dir          string
	r            runjson.Run
	files        []runjson.File
	used         []runjson.ID
	fails, voids []error
}

func (s *srtpCheck) fail(format string, a ...any) {
	s.fails = append(s.fails, fmt.Errorf(format, a...))
}

func (s *srtpCheck) void(err error) {
	if err != nil {
		s.voids = append(s.voids, err)
	}
}

// use adds id to the evidence if the run has it.
func (s *srtpCheck) use(id runjson.ID) {
	if slices.ContainsFunc(s.r.Captures, func(c runjson.Capture) bool { return c.ID == id }) ||
		slices.ContainsFunc(slices.Concat(s.r.Files, s.files), func(f runjson.File) bool { return f.ID == id }) {
		s.used = append(s.used, id)
	}
}

// tap returns what the capture at the VM of host saw.
func (s *srtpCheck) tap(host string) []capture.UDP {
	vm, err := lab.G0b().HostOf(host)
	if err != nil {
		s.void(err)
		return nil
	}
	id := runjson.ID(tapID(vm.Name))
	s.use(id)
	i := slices.IndexFunc(s.r.CaptureHealth, func(h runjson.CaptureHealth) bool { return h.Capture == id })
	if i < 0 || !s.r.CaptureHealth[i].Whole() {
		s.void(fmt.Errorf("%s may lack packets of the call", id))
	}
	pcap, _, _, _ := captureFiles(s.dir, lab.MediaTap(vm.Name))
	udps, _, err := capture.ReadUDP(pcap)
	s.void(err)
	return udps
}

// check looks at every leg's key.
func (s *srtpCheck) check() {
	c, err := g0a.ReadCall(s.dir)
	if err != nil {
		s.void(err)
		return
	}
	t, ok, err := runTopology(s.dir)
	if !ok || err != nil {
		s.void(fmt.Errorf("the topology of Kamailio's pick: %w", cmp.Or(err, fs.ErrNotExist)))
		return
	}
	sip := s.tap("kamailio")
	_, legs, all := g0a.SIPCall(sip, t, c)
	keys, err := srtp.SDESKeys(sip)
	if err == nil && !all {
		err = errors.New("the capture lacks an SDP of the call")
	}
	if err != nil {
		s.void(err)
		return
	}
	for _, at := range []netip.AddrPort{legs.Caller, legs.RelayForCaller, legs.Callee, legs.RelayForCallee} {
		if keys[at] == nil {
			s.fail("the SDP of %v has no key of the profile's suite", at)
		}
	}
	s.void(fmt.Errorf("no rule for variant %q", s.r.Variant))
}
