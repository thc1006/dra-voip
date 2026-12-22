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
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// evidenceRunDir is goodRunDir with the other files a run leaves.
func evidenceRunDir(t *testing.T) string {
	t.Helper()
	dir := goodRunDir(t, plainReply)
	for _, d := range []string{"kamailio", "ua-a/in", "ua-b/in"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var sets, variant strings.Builder
	if err := kamailiocfg.WriteSets(&sets, topology.G0a()); err != nil {
		t.Fatal(err)
	}
	if err := kamailiocfg.WriteVariant(&variant, kamailiocfg.Variant{}); err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]string{
		"ua-a/in/tone.wav": "tone a", "ua-b/in/tone.wav": "tone b",
		"kamailio/g0.cfg": string(kamailio.G0), "kamailio/g0-sets.cfg": sets.String(), "kamailio/g0-variant.cfg": variant.String(),
		"logs/kamailio-check.log": "config file ok\n", "logs/dravoip-g0a-relay-1.log": "Startup complete\n",
		promiscFile: "2025-12-04T00:00:00Z on\n",
		RunIDFile:   "20251203T235959Z-abcd\n",
		CallFile:    `{"caller":"ua-a","callee":"ua-b","duration":"20s"}` + "\n",
	} {
		writeFile(t, dir, name, s)
	}
	// Polls up to the recording's final size, as the wrapper leaves them.
	for _, ua := range []string{"ua-a", "ua-b"} {
		info, err := os.Stat(filepath.Join(dir, ua, "out/rec.wav"))
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, dir, ua+"/out/wavpoll.txt", fmt.Sprintf("1 2 -1\n3 4 44\n5 6 3884\n7 8 7724\n9 10 %d\n", info.Size()))
	}
	// As tcpdump counts them, which the NG measurement checks.
	_, st, err := capture.ReadUDP(filepath.Join(dir, "capture/bridge.pcap"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "capture/tcpdump.stderr", evidenceStderr(st.Frames, 0))
	return dir
}

// evidenceStderr is tcpdump's stderr after it captured n frames and the
// kernel dropped drops.
func evidenceStderr(n, drops int) string {
	return fmt.Sprintf("pid 42\ntcpdump: listening on podman4, link-type EN10MB (Ethernet), snapshot length 262144 bytes\n"+
		"%d packets captured\n%d packets received by filter\n%d packets dropped by kernel\n", n, n+drops, drops)
}

// testSession is the session of a run that started all its containers.
func testSession() Session {
	t := topology.G0a()
	callee, _ := CalleeArgs(t, m01)
	caller, _ := CallerArgs(t, m01)
	id := func(ref string) string { return "sha256:" + fakeID(ref) }
	return Session{
		Setup: Setup{Network: t.Network, Bridge: "podman4", Containers: []Container{
			{"dravoip-g0a-relay-1", id(RTPengineImage), RelayArgs(t.Relays[0])},
			{"dravoip-g0a-relay-2", id(RTPengineImage), RelayArgs(t.Relays[1])},
			{"dravoip-g0a-kamailio", id(kamailiocfg.Image), KamailioArgs(false)},
		}},
		Call: CallRecord{UAs: []Container{
			{"dravoip-g0a-ua-b", id(PjsuaImage), callee},
			{"dravoip-g0a-ua-a", id(PjsuaImage), caller},
		}},
	}
}

func evidence(t *testing.T, dir string, s Session) runjson.Run {
	t.Helper()
	r, err := Evidence(EvidenceInput{Dir: dir, Topology: topology.G0a(), Call: m01, Session: s})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestEvidenceFiles(t *testing.T) {
	dir := evidenceRunDir(t)
	r := evidence(t, dir, testSession())
	want := map[string]string{
		"ua-a-wav": "ua-a/out/rec.wav", "ua-a-log": "ua-a/out/pjsua.log", "ua-a-stdout": "ua-a/out/stdout.log",
		"ua-a-wav-poll": "ua-a/out/wavpoll.txt", "ua-a-tone": "ua-a/in/tone.wav",
		"ua-b-wav": "ua-b/out/rec.wav", "ua-b-log": "ua-b/out/pjsua.log", "ua-b-stdout": "ua-b/out/stdout.log",
		"ua-b-wav-poll": "ua-b/out/wavpoll.txt", "ua-b-tone": "ua-b/in/tone.wav",
		"bridge-pcap": "capture/bridge.pcap", "bridge-stderr": "capture/tcpdump.stderr",
		"kamailio-cfg": "kamailio/g0.cfg", "kamailio-sets": "kamailio/g0-sets.cfg", "kamailio-variant": "kamailio/g0-variant.cfg",
		"kamailio-check-log": "logs/kamailio-check.log", "dravoip-g0a-relay-1-log": "logs/dravoip-g0a-relay-1.log",
		"dravoip-g0a-kamailio-log": "logs/dravoip-g0a-kamailio.log", "bridge-promisc": promiscFile,
		"bridge-link-stats-before": LinkStatsFiles[0], "bridge-link-stats-after": LinkStatsFiles[1], "call-params": CallFile,
		"bridge-snmp-before": snmpFiles[0], "bridge-snmp-after": snmpFiles[1],
	}
	kinds := map[string]runjson.FileKind{"wav": "wav", "log": "pjsua-log", "stdout": "pjsua-stdout", "poll": "wav-poll",
		"tone": "tone", "pcap": "pcap", "stderr": "tcpdump-stderr", "cfg": "kamailio-cfg", "sets": "kamailio-cfg",
		"variant": "kamailio-cfg", "promisc": "promisc", "before": "link-stats", "after": "link-stats", "params": "call-params"}
	if len(r.Files) != len(want) {
		t.Errorf("%d files, want %d: %+v", len(r.Files), len(want), r.Files)
	}
	for _, f := range r.Files {
		if want[string(f.ID)] != string(f.Path) {
			t.Errorf("file %s at %s, want %q", f.ID, f.Path, want[string(f.ID)])
		}
		kind := kinds[string(f.ID)[strings.LastIndex(string(f.ID), "-")+1:]]
		switch {
		case strings.HasPrefix(string(f.Path), "logs/"):
			kind = "container-log"
		case strings.HasPrefix(string(f.ID), "bridge-snmp-"):
			kind = "ip-counters"
		}
		if f.Kind != kind {
			t.Errorf("file %s is a %s, want %s", f.ID, f.Kind, kind)
		}
		out, err := exec.Command("sha256sum", filepath.Join(dir, string(f.Path))).Output()
		info, serr := os.Stat(filepath.Join(dir, string(f.Path)))
		if err != nil || serr != nil || string(f.SHA256) != strings.Fields(string(out))[0] || f.Bytes != info.Size() {
			t.Errorf("file %s: sha256 %s, %d bytes; sha256sum says %q (%v), stat %v", f.ID, f.SHA256, f.Bytes, out, err, serr)
		}
	}
}

func TestEvidenceFilesNAT(t *testing.T) {
	dir := evidenceRunDir(t)
	writeFile(t, dir, "capture/nat-inside.pcap", "pcap")
	writeFile(t, dir, "capture/nat-inside.stderr", "listening on podman10\n")
	r := evidence(t, dir, testSession())
	for id, want := range map[runjson.ID]runjson.File{
		"nat-inside-pcap":   {Kind: "pcap", Path: "capture/nat-inside.pcap"},
		"nat-inside-stderr": {Kind: "tcpdump-stderr", Path: "capture/nat-inside.stderr"},
	} {
		i := slices.IndexFunc(r.Files, func(f runjson.File) bool { return f.ID == id })
		if i < 0 {
			t.Errorf("no file %s", id)
		} else if f := r.Files[i]; f.Kind != want.Kind || f.Path != want.Path {
			t.Errorf("file %s is a %s at %s, want %s at %s", id, f.Kind, f.Path, want.Kind, want.Path)
		}
	}
}

func TestEvidenceUAArgv(t *testing.T) {
	topo := topology.G0a()
	callee, _ := CalleeArgs(topo, m01)
	caller, _ := CallerArgs(topo, m01)
	dir := evidenceRunDir(t)
	if err := os.Remove(filepath.Join(dir, "ua-b/out/pjsua.log")); err != nil {
		t.Fatal(err)
	}
	r := evidence(t, dir, testSession())
	want := []runjson.UA{
		{Name: "ua-b", Host: "g0a-host", Image: runjson.ImageID("sha256:" + fakeID(PjsuaImage)), Argv: append([]string{"pjsua"}, callee...),
			WAV: "ua-b-wav", Stdout: "ua-b-stdout", WAVPoll: "ua-b-wav-poll"},
		{Name: "ua-a", Host: "g0a-host", Image: runjson.ImageID("sha256:" + fakeID(PjsuaImage)), Argv: append([]string{"pjsua"}, caller...),
			WAV: "ua-a-wav", Log: "ua-a-log", Stdout: "ua-a-stdout", WAVPoll: "ua-a-wav-poll"},
	}
	if !slices.EqualFunc(r.UAs, want, func(a, b runjson.UA) bool {
		return a.Name == b.Name && slices.Equal(a.Argv, b.Argv) && a.Image == b.Image &&
			a.Host == b.Host && a.WAV == b.WAV && a.Log == b.Log && a.Stdout == b.Stdout && a.WAVPoll == b.WAVPoll
	}) {
		t.Errorf("uas\n%+v\nwant\n%+v", r.UAs, want)
	}
	relayID := runjson.ImageID("sha256:" + fakeID(RTPengineImage))
	if len(r.Relays) != 2 || r.Relays[0].Name != "relay-1" || r.Relays[1].Name != "relay-2" || r.Relays[0].Host != "g0a-host" ||
		r.Relays[0].Image != relayID || !slices.Equal(r.Relays[0].Argv, runjson.Texts(RelayArgs(topo.Relays[0]))) {
		t.Errorf("relays %+v", r.Relays)
	}

	// A UA without a recording stays, with the recording unmeasured.
	if err := os.Remove(filepath.Join(dir, "ua-a/out/rec.wav")); err != nil {
		t.Fatal(err)
	}
	if r := evidence(t, dir, testSession()); len(r.UAs) != 2 || r.UAs[1].Name != "ua-a" || r.UAs[1].WAV != "" || r.UAs[1].Stdout != "ua-a-stdout" {
		t.Errorf("uas %+v, want ua-a without its recording", r.UAs)
	}
}

func TestRecFileMatchesPoller(t *testing.T) {
	topo := topology.G0a()
	callee, _ := CalleeArgs(topo, m01)
	caller, _ := CallerArgs(topo, m01)
	for _, args := range [][]string{caller, callee} {
		if !slices.Contains(args, "--rec-file="+RecFile) {
			t.Errorf("%q lacks --rec-file=%s", args, RecFile)
		}
	}
	b, err := os.ReadFile("../../../images/pjsua/Containerfile")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(strings.Split(string(b), "\n"), "ENV WAVPOLL_FILE="+RecFile) {
		t.Errorf("images/pjsua/Containerfile does not set WAVPOLL_FILE to %s", RecFile)
	}
}

// captureSession is testSession with the capture of evidenceRunDir.
func captureSession() Session {
	s := testSession()
	t0 := time.Unix(1764806400, 0).UTC() // newPcapFileAt's first packet is 20 ms later
	s.Setup.Capture = CaptureRecord{Start: t0, SignalAt: t0.Add(30 * time.Second), End: t0.Add(31 * time.Second),
		Stop: StopResult{DropsKnown: true, Signaled: true}, Tcpdump: "4.99.5", Libpcap: "1.10.5",
		Argv: DefaultTcpdump(&containers.Runtime{Name: "podman"}).Command("podman4").Args}
	return s
}

func TestCaptureRecord(t *testing.T) {
	dir := evidenceRunDir(t)
	writeFile(t, dir, promiscFile, "2025-12-04T00:00:00Z on\n2025-12-04T00:00:01Z error: exit status 1\n2025-12-04T00:00:02Z off\n")
	s := captureSession()
	r := evidence(t, dir, s)
	if len(r.Captures) != 1 {
		t.Fatalf("captures %+v, want one", r.Captures)
	}
	c := r.Captures[0]
	last, _, err := capture.LastRecordTime(filepath.Join(dir, "capture/bridge.pcap"))
	if err != nil {
		t.Fatal(err)
	}
	cs := s.Setup.Capture
	t0 := time.Unix(1764806400, 0).UTC()
	stderr, err := os.ReadFile(filepath.Join(dir, "capture/tcpdump.stderr"))
	if err != nil {
		t.Fatal(err)
	}
	want := runjson.Capture{ID: "bridge", Host: "g0a-host", Netns: "rootless-netns", Interface: "podman4", LinkType: "EN10MB",
		Tcpdump: "4.99.5", Libpcap: "1.10.5", Snaplen: 262144, ImmediateMode: true, Start: cs.Start, End: cs.End, Stderr: runjson.Text(stderr),
		Stop: runjson.CaptureStop{Signal: "SIGINT", At: &cs.SignalAt}, LastPacketAt: &last, TailComplete: true, StatsPrinted: true,
		KernelDrops: new(0), Promisc: []runjson.PromiscSample{{At: t0, On: true}, {At: t0.Add(2 * time.Second)}},
		PCAP: "bridge-pcap", StderrFile: "bridge-stderr", TxDropped: &runjson.TxDropped{Before: 12, After: 12, Stats: "bridge-link-stats-before"}}
	if !reflect.DeepEqual(c, want) {
		t.Errorf("capture\n%+v\nwant\n%+v", c, want)
	}

	// A drop count without the statistics is not recorded.
	writeFile(t, dir, "capture/tcpdump.stderr", "pid 42\ntcpdump: listening on podman4\n2 packets dropped by interface\n")
	if c := evidence(t, dir, s).Captures[0]; c.StatsPrinted || c.KernelDrops != nil || c.DroppedByInterface != nil {
		t.Errorf("capture without statistics %+v", c)
	}

	// A count of interface drops, no --immediate-mode, not signaled, on
	// docker.
	writeFile(t, dir, "capture/tcpdump.stderr", "pid 42\ntcpdump: listening on podman4\n"+
		"3 packets captured\n5 packets received by filter\n0 packets dropped by kernel\n2 packets dropped by interface\n")
	s.Setup.Capture.SignalAt, s.Setup.Capture.Argv = time.Time{}, []string{"tcpdump", "-i", "podman4", "-w", "-"}
	rt, _ := dockerHost(nil)
	r, err = Evidence(EvidenceInput{Dir: dir, Topology: topology.G0a(), Call: m01, Session: s, Runtime: rt})
	if err != nil || len(r.Captures) != 1 {
		t.Fatalf("Evidence = %+v, %v", r.Captures, err)
	}
	c = r.Captures[0]
	if c.KernelDrops == nil || *c.KernelDrops != 0 || c.DroppedByInterface == nil || *c.DroppedByInterface != 2 || c.ImmediateMode ||
		c.Stop.Signal != "none" || c.Stop.At != nil || c.Netns != "host" {
		t.Errorf("capture %+v", c)
	}

	// Without a promisc reading, no valid record can be made.
	writeFile(t, dir, promiscFile, "2025-12-04T00:00:00Z error: exit status 1\n")
	if r := evidence(t, dir, s); len(r.Captures) > 0 {
		t.Errorf("captures %+v with no promisc reading", r.Captures)
	}
}

// withImages is s with the images and build inputs of the fakes, written
// into run directory dir.
func withImages(t *testing.T, dir string, s Session) Session {
	t.Helper()
	for _, d := range []string{"images/pjsua", "images/rtpengine"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, v := range pjsuaInputs {
		writeFile(t, dir, "images/pjsua/"+name, v)
	}
	writeFile(t, dir, "images/rtpengine/sbom.txt", "libc6\n")
	for _, im := range runImages {
		img := Image{Name: im.name, Ref: im.ref, ID: "sha256:" + fakeID(im.ref)}
		if im.ours {
			if err := json.Unmarshal([]byte(imageLabels(im.ref)), &img.Labels); err != nil {
				t.Fatal(err)
			}
		}
		s.Setup.Images = append(s.Setup.Images, img)
	}
	return s
}

func TestImageInputs(t *testing.T) {
	dir := evidenceRunDir(t)
	r := evidence(t, dir, withImages(t, dir, testSession()))
	base := runjson.PinnedRef("docker.io/library/debian:trixie-slim@sha256:" + strings.Repeat("8a", 32))
	apt := &runjson.AptSnapshot{Debian: "20261130T210532Z", DebianSecurity: "20261130T220659Z"}
	want := []runjson.Image{
		{Name: "rtpengine", Ref: RTPengineImage, ID: runjson.ImageID("sha256:" + fakeID(RTPengineImage)), Base: base, AptSnapshot: apt,
			Upstream: runjson.Upstream{Version: "mr26.0.1.30", Commit: runjson.UpstreamCommit(strings.Repeat("b7", 20))}, SBOM: "rtpengine-sbom"},
		{Name: "kamailio", Ref: kamailiocfg.Image, ID: runjson.ImageID("sha256:" + fakeID(kamailiocfg.Image)),
			RepoDigest: "ghcr.io/kamailio/kamailio-ci@sha256:232dffbfb979cb74400df0df4c0519470aeb096acb3380388f28627b811084c4",
			Upstream:   runjson.Upstream{Version: "6.1.6"}},
		{Name: "pjsua", Ref: PjsuaImage, ID: runjson.ImageID("sha256:" + fakeID(PjsuaImage)), Base: base, AptSnapshot: apt,
			Upstream: runjson.Upstream{Version: "2.18-9-g1ddb4e0f", Commit: runjson.UpstreamCommit(strings.Repeat("1d", 20)),
				Patch: &runjson.Patch{Description: "wav_writer.c: pj_file_flush after each batch", Content: flushPatch,
					SHA256: runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256([]byte(flushPatch))))}},
			SBOM: "pjsua-sbom"},
	}
	if !reflect.DeepEqual(r.Build.Images, want) {
		t.Errorf("images\n%+v\nwant\n%+v", r.Build.Images, want)
	}
	if want := (&runjson.PjsuaBuild{ConferenceBackend: "PJMEDIA_CONF_PARALLEL_BRIDGE_BACKEND", ConfigSiteSHA256: runjson.SHA256(strings.Repeat("ab", 32))}); !reflect.DeepEqual(r.Build.Pjsua, want) {
		t.Errorf("pjsua build %+v, want %+v", r.Build.Pjsua, want)
	}
	for _, id := range []runjson.ID{"pjsua-sbom", "rtpengine-sbom"} {
		if !slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.ID == id && f.Kind == "sbom" }) {
			t.Errorf("no sbom file %s in %+v", id, r.Files)
		}
	}

	writeFile(t, dir, "images/pjsua/configure-args.txt", "--disable-video\n--disable-ssl\n")
	writeFile(t, dir, "images/pjsua/conf-backend.txt", "PJMEDIA_CONF_SWITCH_BOARD_BACKEND\n")
	r = evidence(t, dir, withImages(t, t.TempDir(), testSession()))
	if p := r.Build.Pjsua; p == nil || !slices.Equal(p.ConfigureArgs, []string{"--disable-video", "--disable-ssl"}) || p.ConferenceBackend != "PJMEDIA_CONF_SWITCH_BOARD_BACKEND" {
		t.Errorf("pjsua build %+v", p)
	}
}

func TestNGRequests(t *testing.T) {
	dir := evidenceRunDir(t)
	m, err := MeasureNGSizes(dir, topology.G0a())
	if err != nil || len(m.NGRequests) == 0 {
		t.Fatalf("MeasureNGSizes = %+v, %v", m, err)
	}
	r := evidence(t, dir, testSession())
	if len(r.NGRequests) != len(m.NGRequests) || r.Events.NGCommands != m.NGCommands {
		t.Fatalf("ngRequests %+v, ngCommands %d; want %+v", r.NGRequests, r.Events.NGCommands, m)
	}
	for i, q := range m.NGRequests {
		if r.NGRequests[i] != q {
			t.Errorf("ngRequests[%d] = %+v, want %+v", i, r.NGRequests[i], q)
		}
	}

	// A capture that cannot be measured whole gives none.
	writeFile(t, dir, "capture/tcpdump.stderr", evidenceStderr(1, 0))
	if r := evidence(t, dir, testSession()); len(r.NGRequests) > 0 || r.Events.NGCommands != 0 {
		t.Errorf("ngRequests %+v, ngCommands %d from a capture missing frames", r.NGRequests, r.Events.NGCommands)
	}
}
