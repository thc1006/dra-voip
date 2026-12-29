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
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/srtp"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// What the relay and pjsua log of a packet they refuse. RTPengine
// rate-limits its log, so one line stands for all of a call's.
const (
	badTagLine = "Discarded invalid SRTP packet: authentication failed"
	replayLine = "err=replay check failed"
	pjsuaEnd   = "PJSUA destroyed...\n" // a whole log's last line
)

// srtpJudgment judges, in the run r of F05 in dir, that every leg had an
// SDES key and that the relay or the callee refused the injected SRTP, and
// in one of M01-DTLS what dtls checks. files has the relays' logs, which r
// does not list yet.
func srtpJudgment(dir string, r runjson.Run, files []runjson.File) runjson.Judgment {
	j := runjson.Judgment{ID: "path-srtp", Kind: "path", Result: "holds"}
	if len(r.Captures) > 0 {
		j.EvidenceFrom, j.EvidenceTo = &r.Captures[0].Start, &r.Captures[0].End
	}
	s := srtpCheck{dir: dir, r: r, files: files}
	if itemOf(r).overDTLS() {
		s.dtls()
	} else {
		s.check()
	}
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

// tap returns what the capture at the VM of host saw, and whether that is
// all of it.
func (s *srtpCheck) tap(host string) (udps []capture.UDP, whole bool) {
	vm, err := lab.G0b().HostOf(host)
	if err != nil {
		s.void(err)
		return nil, false
	}
	id := runjson.ID(tapID(vm.Name))
	s.use(id)
	i := slices.IndexFunc(s.r.CaptureHealth, func(h runjson.CaptureHealth) bool { return h.Capture == id })
	if whole = i >= 0 && s.r.CaptureHealth[i].Whole(); !whole {
		s.void(fmt.Errorf("%s may lack packets of the call", id))
	}
	pcap, _, _, _ := captureFiles(s.dir, lab.MediaTap(vm.Name))
	udps, _, err = capture.ReadUDP(pcap)
	s.void(err)
	return udps, whole && err == nil
}

// srtpLeg is the RTP packets of one leg, by how their receiver reads them.
type srtpLeg struct{ good, replays, badTag int }

func (s *srtpCheck) leg(udps []capture.UDP, keys srtp.Keys, from, to netip.AddrPort) (l srtpLeg) {
	is := func(u capture.UDP) bool { return u.Src == from && u.Dst == to }
	good, dropped, err := srtp.Open(udps, keys)
	s.void(err)
	for _, u := range good {
		if is(u) {
			l.good++
		}
	}
	for _, d := range dropped {
		switch {
		case !is(d.UDP):
		case d.Replay:
			l.replays++
		default:
			l.badTag++
		}
	}
	return l
}

// call returns the run's call, its relay, the SIP that Kamailio saw and the
// legs in it, or false when it cannot.
func (s *srtpCheck) call() (c g0a.Call, relay topology.Relay, sip []capture.UDP, legs g0a.Legs, ok bool) {
	c, err := g0a.ReadCall(s.dir)
	if err != nil {
		s.void(err)
		return
	}
	t, found, err := runTopology(s.dir)
	if !found || err != nil {
		s.void(fmt.Errorf("the topology of Kamailio's pick: %w", cmp.Or(err, fs.ErrNotExist)))
		return
	}
	if relay, err = t.Relay(t.Sets[c.Caller]); err != nil {
		s.void(err)
		return c, relay, nil, legs, false
	}
	sip, _ = s.tap("kamailio")
	if _, legs, ok = g0a.SIPCall(sip, t, c); !ok {
		s.void(errors.New("the capture lacks an SDP of the call"))
	}
	return c, relay, sip, legs, ok
}

// check looks at every leg's key and at what the relay and the callee did
// with the injected packets.
func (s *srtpCheck) check() {
	c, relay, sip, legs, ok := s.call()
	if !ok {
		return
	}
	keys, err := srtp.SDESKeys(sip)
	if err != nil {
		s.void(err)
		return
	}
	for _, at := range []netip.AddrPort{legs.Caller, legs.RelayForCaller, legs.Callee, legs.RelayForCallee} {
		if keys[at] == nil {
			s.fail("the SDP of %v has no key of the profile's suite", at)
		}
	}
	udps, whole := s.tap(relay.Name)
	in := s.leg(udps, keys, legs.Caller, legs.RelayForCaller)
	udps, _ = s.tap(c.Callee)
	on := s.leg(udps, keys, legs.RelayForCallee, legs.Callee)
	if on.badTag > 0 {
		s.fail("%s sent %s %d packets with a wrong tag", relay.Name, c.Callee, on.badTag)
	}
	if on.good == 0 {
		s.void(fmt.Errorf("the tap of %s has no packet of the call", c.Callee))
	}
	if whole && on.good > in.good {
		s.fail("%s sent %s %d packets of the caller's %d", relay.Name, c.Callee, on.good, in.good)
	}
	readings := string(s.r.Variant) + ".readings.txt"
	s.use(runjson.ID(s.r.Variant) + "-readings")
	b, err := os.ReadFile(filepath.Join(s.dir, "injections", readings))
	s.void(err)
	sent := strings.Count(string(b), "sent ")
	arrived := func(n int) {
		if sent == 0 || n != sent {
			s.void(fmt.Errorf("%d of the %d injected packets reached %s", n, sent, relay.Name))
		}
	}
	switch s.r.Variant {
	case g0a.ReplayID:
		arrived(in.replays)
		s.replaysRefused(c.Callee, on.replays)
	case g0a.WrongKeyID:
		arrived(in.badTag)
		if on.replays > 0 {
			s.fail("%s sent %s %d packets beside the caller's", relay.Name, c.Callee, on.replays)
		}
		s.badTagsCounted(c.Caller, relay.Name, legs.RelayForCaller.Port(), in.badTag)
	default:
		s.void(fmt.Errorf("no rule for variant %q", s.r.Variant))
	}
}

// replaysRefused checks that callee logged each of the n replayed packets
// that reached it as refused. The relay may pass them on.
func (s *srtpCheck) replaysRefused(callee string, n int) {
	s.use(runjson.ID(callee + "-log"))
	log, err := os.ReadFile(filepath.Join(s.dir, callee, "out", "pjsua.log"))
	if err == nil && !bytes.HasSuffix(log, []byte(pjsuaEnd)) {
		err = fmt.Errorf("the pjsua.log of %s is cut", callee)
	}
	if err != nil {
		s.void(err)
		return
	}
	if got := bytes.Count(log, []byte(replayLine)); got < n {
		s.fail("%s logged %d of the %d replayed packets it got as refused", callee, got, n)
	}
}

// badTagsCounted checks that relay counted the n packets under a wrong key
// that reached its port in caller's call as errors, and logged them.
func (s *srtpCheck) badTagsCounted(caller, relay string, port uint16, n int) {
	s.use(runjson.ID(caller + "-ng-query"))
	errs, err := relayErrors(filepath.Join(s.dir, g0a.QueryFile(caller)), port)
	s.void(err)
	if err == nil && errs < int64(n) {
		s.fail("%s counted %d errors for %d packets under a wrong key", relay, errs, n)
	}
	id := runjson.ID("g2-" + relay + "-log")
	i := slices.IndexFunc(s.files, func(f runjson.File) bool { return f.ID == id })
	if i < 0 {
		s.void(fmt.Errorf("no log of %s", relay))
		return
	}
	s.use(id)
	log, err := os.ReadFile(filepath.Join(s.dir, string(s.files[i].Path)))
	if err == nil && !bytes.Contains(log, []byte(badTagLine)) {
		// It may have been cut; the error count above decides.
		err = fmt.Errorf("the log of %s has no %q", relay, badTagLine)
	}
	s.void(err)
}

// relayErrors returns how many errors the relay's reply to a query in file
// counts for the stream on its port.
func relayErrors(file string, port uint16) (int64, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return 0, err
	}
	v, _, err := offline.DecodeBencode(b, 0)
	if err != nil {
		return 0, err
	}
	reply, _ := v.(map[string]any)
	tags, _ := reply["tags"].(map[string]any)
	for _, tag := range tags {
		tg, _ := tag.(map[string]any)
		medias, _ := tg["medias"].([]any)
		for _, m := range medias {
			md, _ := m.(map[string]any)
			streams, _ := md["streams"].([]any)
			for _, s := range streams {
				st, _ := s.(map[string]any)
				stats, _ := st["stats"].(map[string]any)
				n, ok := stats["errors"].(int64)
				if ok && st["local port"] == int64(port) {
					return n, nil
				}
			}
		}
	}
	return 0, fmt.Errorf("the relay's reply has no error count of port %d", port)
}
