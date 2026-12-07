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

package g0a

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// TestRunJSONBinding checks that what run.json records of a synthetic M01
// run is of that run: its ID, commit, the images its containers ran, its
// files as they are, times inside the run, and one call's SIP, RTP and WAV.
func TestRunJSONBinding(t *testing.T) {
	// With the g0a tag the fake git is not built in, and the real one
	// reports the checkout's HEAD.
	t.Setenv(TestCommitVar, testCommit)
	r, dir := smokeRun(t)
	id, err := os.ReadFile(filepath.Join(dir, RunIDFile))
	if err != nil || string(r.RunID) != strings.TrimSpace(string(id)) {
		t.Errorf("runID %s, run directory claimed for %q (%v)", r.RunID, id, err)
	}
	if r.Commits.Test != runjson.Commit(testCommit) || r.Commits.Analyzer != r.Commits.Test {
		t.Errorf("commits %+v, want %s", r.Commits, testCommit)
	}
	images := map[string]runjson.ImageID{}
	for _, im := range r.Build.Images {
		images[im.Ref] = im.ID
	}
	s := testSession()
	for _, ua := range r.UAs {
		if ua.Image != images[PjsuaImage] || ua.Image != runjson.ImageID(s.Call.UAs[0].Image) {
			t.Errorf("ua %s runs %s; pjsua image %s, container %s", ua.Name, ua.Image, images[PjsuaImage], s.Call.UAs[0].Image)
		}
		if ua.WAV != runjson.ID(ua.Name+"-wav") {
			t.Errorf("ua %s has recording %s", ua.Name, ua.WAV)
		}
	}
	for _, p := range r.Relays {
		if p.Image != images[RTPengineImage] {
			t.Errorf("relay %s runs %s, want %s", p.Name, p.Image, images[RTPengineImage])
		}
	}
	if r.Kamailio == nil || r.Kamailio.Image != images[kamailiocfg.Image] {
		t.Errorf("kamailio %+v, want image %s", r.Kamailio, images[kamailiocfg.Image])
	}
	for _, f := range r.Files {
		sum, n, err := hashFile(filepath.Join(dir, string(f.Path)))
		if err != nil || runjson.SHA256(sum) != f.SHA256 || n != f.Bytes {
			t.Errorf("file %s: recorded %s, %d bytes; the run directory has %s, %d (%v)", f.Path, f.SHA256, f.Bytes, sum, n, err)
		}
	}
	in := func(name string, at time.Time) {
		if at.Before(r.Start) || at.After(r.End) {
			t.Errorf("%s at %v, outside the run, %v to %v", name, at, r.Start, r.End)
		}
	}
	c := r.Captures[0]
	in("capture start", c.Start)
	in("capture end", c.End)
	for _, p := range c.Promisc {
		in("promisc reading", p.At)
	}
	for _, q := range r.NGRequests {
		in("NG request", q.At)
	}
	// The call is the one of the caller's INVITE in this run's capture.
	if len(r.Resolved.CallIDs) != 1 || r.Resolved.CallIDs[0] != "c1" {
		t.Errorf("call IDs %q, want the INVITE's c1", r.Resolved.CallIDs)
	}
	for _, d := range r.Directions {
		if d.CallID != "c1" {
			t.Errorf("direction %s to %s of call %s", d.From, d.To, d.CallID)
		}
	}
	for _, p := range r.Resolved.RelayPorts {
		want := map[string]int{"ua-a": int(rtpLegs.RelayForCaller.Port()), "ua-b": int(rtpLegs.RelayForCallee.Port())}[p.UA]
		if p.CallID != "c1" || p.Port != want {
			t.Errorf("relay port %+v, want %d from the SDP of c1", p, want)
		}
	}
}

// TestRunJSONMeasuredOnly checks that run.json claims nothing the smoke
// did not measure: no oracle hash, seed, lab, calibration, outcome or
// verdict, no w0 offset, and no drop count tcpdump did not print.
func TestRunJSONMeasuredOnly(t *testing.T) {
	r, dir := smokeRun(t)
	if r.OracleSHA256 != "" || r.Seed != nil || r.Lab != nil || r.Calibration != nil || r.Outcome != nil || r.Verdict != nil {
		t.Errorf("run.json claims more than a smoke run measures: %+v", r)
	}
	for _, d := range r.Directions {
		if d.FirstRTPOffsetMs != nil {
			t.Errorf("direction %s to %s has a w0 offset", d.From, d.To)
		}
	}
	if c := r.Captures[0]; c.KernelDrops == nil || *c.KernelDrops != 0 || c.DroppedByInterface != nil {
		t.Errorf("drops %v, by interface %v; want the 0 tcpdump printed and none", c.KernelDrops, c.DroppedByInterface)
	}
	writeFile(t, dir, "capture/tcpdump.stderr", "pid 42\ntcpdump: listening on podman4\n")
	r = evidence(t, dir, captureSession())
	if c := r.Captures[0]; c.KernelDrops != nil || c.StatsPrinted {
		t.Errorf("drops %v, statistics printed %v, from a tcpdump that printed none", c.KernelDrops, c.StatsPrinted)
	}
}

// TestEvidenceOneCall checks that a second call's INVITE in the capture
// does not replace the call of the run.
func TestEvidenceOneCall(t *testing.T) {
	udps, _, err := capture.ReadUDP(filepath.Join(evidenceRunDir(t), "capture/bridge.pcap"))
	if err != nil {
		t.Fatal(err)
	}
	other := capture.UDP{Src: sipA, Dst: sipKam, IfIndex: -1, CaptureInterface: -1,
		Payload: sipMsg("INVITE sip:ua-b@10.77.10.22 SIP/2.0", "1 INVITE", "c2", "ua-a", sdp("10.77.10.21", 4002))}
	callID, legs, ok := sipCall(append(udps, other), topology.G0a(), m01)
	if callID != "c1" || !ok || legs.Caller != rtpLegs.Caller {
		t.Errorf("sipCall = %s, %+v, %v; want c1 and its legs", callID, legs, ok)
	}
}
