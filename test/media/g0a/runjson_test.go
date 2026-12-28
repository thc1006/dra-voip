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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gopacket/gopacket/pcapgo"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// smokeRun is the evidence of a whole M01 smoke run in a run directory,
// and the directory.
func smokeRun(t *testing.T) (runjson.Run, string) {
	t.Helper()
	return smokeRunIn(t, nil)
}

// smokeRunIn is smokeRun with edit, if any, applied to the directory and
// the evidence input first.
func smokeRunIn(t *testing.T, edit func(dir string, in *EvidenceInput)) (runjson.Run, string) {
	t.Helper()
	in := smokeInput(t)
	dir, s := in.Dir, in.Session
	if edit != nil {
		edit(dir, &in)
	}
	r, err := Evidence(in)
	if err != nil {
		t.Fatal(err)
	}
	r.Smoke = SmokeChecks(append([]Check{RunCheck(nil, s)}, Analyze(dir, topology.G0a(), m01)...))
	return r, dir
}

// smokeInput is the evidence input of an M01 run in a new run directory.
func smokeInput(t *testing.T) EvidenceInput {
	t.Helper()
	dir := evidenceRunDir(t)
	s := withImages(t, dir, captureSession())
	t0 := time.Unix(1764806400, 0).UTC()
	s.Start, s.End = t0.Add(-time.Second), t0.Add(32*time.Second)
	for _, at := range []runjson.CfgReadAt{"start", "end"} {
		s.Setup.CfgReads = append(s.Setup.CfgReads, runjson.CfgRead{At: at, Group: "core", Name: "use_dns_failover", Value: "0"},
			runjson.CfgRead{At: at, Group: "tm", Name: "cancel_b_method", Value: "1"})
	}
	rt := &containers.Runtime{Name: "podman", Cmd: func(context.Context, ...string) ([]byte, []byte, error) { return []byte("5.4.2\n"), nil, nil }}
	return EvidenceInput{Dir: dir, CaseID: "M01", Topology: topology.G0a(), Call: m01, Session: s, Runtime: rt}
}

// TestEvidencePcapLacksDatagrams wants a valid run.json of a run whose
// pcap lacks datagrams though tcpdump dropped none, without NG requests.
func TestEvidencePcapLacksDatagrams(t *testing.T) {
	first := func(t *testing.T) []byte { return fragments(t, ngKam, ngRelay1, make([]byte, 200), 108)[0] }
	for want, frame := range map[string]func(*testing.T) []byte{
		"has 1 frames cut short":                     func(t *testing.T) []byte { f := first(t); return f[:len(f)-1] },
		"has 1 fragments not put together":           first,
		"holds %d of the %d frames tcpdump captured": nil,
	} {
		t.Run(want, func(t *testing.T) {
			r, _ := smokeRunIn(t, func(dir string, _ *EvidenceInput) {
				name := filepath.Join(dir, "capture/bridge.pcap")
				_, st, err := capture.ReadUDP(name)
				if err != nil {
					t.Fatal(err)
				}
				writeFile(t, dir, "capture/tcpdump.stderr", evidenceStderr(st.Frames+1, 0))
				if frame == nil {
					want = fmt.Sprintf(want, st.Frames, st.Frames+1)
					return
				}
				f, err := os.OpenFile(name, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				p := pcapFile{t: t, f: f, w: pcapgo.NewWriter(f), at: time.Unix(1764806429, 0)}
				p.ipFrame(frame(t))
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
			})
			for _, h := range r.CaptureHealth {
				if h.Whole() {
					t.Errorf("the health of %s is whole: %+v", h.Capture, h)
				}
			}
			for _, d := range r.Directions {
				if !slices.Contains(d.Loss.EndToEnd.CaptureIncomplete, r.Captures[0].ID) {
					t.Errorf("%s to %s: loss counts %+v do not name the capture", d.From, d.To, d.Loss)
				}
			}
			if err := r.Validate(); len(r.CaptureHealth) == 0 || len(r.Directions) != 2 || err != nil || r.Captures[0].Lost != want || len(r.NGRequests) > 0 || r.Events.Calls != 1 {
				t.Errorf("lost %q, %d NG requests, %d calls, Validate: %v; want %q, none and 1", r.Captures[0].Lost, len(r.NGRequests), r.Events.Calls, err, want)
			}
		})
	}
}

// TestEvidenceUnreadableCapture fails the evidence step on a capture file
// that exists but cannot be read, and records no capture without it.
func TestEvidenceUnreadableCapture(t *testing.T) {
	for _, f := range []string{"capture/bridge.pcap", "capture/tcpdump.stderr", promiscFile} {
		t.Run(f, func(t *testing.T) {
			in := smokeInput(t)
			p := filepath.Join(in.Dir, f)
			if err := errors.Join(os.Remove(p), os.Mkdir(p, 0o755)); err != nil {
				t.Fatal(err)
			}
			if _, err := Evidence(in); err == nil || !strings.Contains(err.Error(), "is a directory") {
				t.Errorf("Evidence = %v; want the read error of %s", err, f)
			}
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if r, err := Evidence(in); err != nil || len(r.Captures) != 0 {
				t.Errorf("Evidence without %s: %d captures, %v; want none", f, len(r.Captures), err)
			}
		})
	}
}

// TestEvidenceBrokenPCAP fails the evidence step on a pcap that does not
// parse, unless tcpdump never got to listen: that leaves an empty one.
func TestEvidenceBrokenPCAP(t *testing.T) {
	for name, content := range map[string]string{"empty": "", "garbled": "not a capture"} {
		t.Run(name, func(t *testing.T) {
			in := smokeInput(t)
			if err := os.WriteFile(filepath.Join(in.Dir, "capture/bridge.pcap"), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := Evidence(in); err == nil || !strings.Contains(err.Error(), "bridge.pcap: ") {
				t.Errorf("Evidence = %v; want the parse error of bridge.pcap", err)
			}
			in.Session.Setup.Capture = CaptureRecord{}
			if r, err := Evidence(in); err != nil || len(r.Captures) != 0 {
				t.Errorf("Evidence of a capture that did not start: %d captures, %v; want none", len(r.Captures), err)
			}
		})
	}
}

func TestRunJSONSmoke(t *testing.T) {
	r, dir := smokeRun(t)
	if err := WriteRunJSON(dir, r); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(dir, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	got, err := runjson.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	if got.Verdict != nil || got.Purpose != "smoke" || got.Environment != "g0a-podman" || got.CaseID != "M01" || got.Attempt != 1 ||
		got.RunID != "20251203T235959Z-abcd" || got.Smoke[0] != (runjson.SmokeCheck{Name: "run", OK: true}) {
		t.Errorf("run.json %+v", got)
	}
	if got.Events != (runjson.Events{Calls: 1, NGCommands: got.Events.NGCommands}) || len(got.Resolved.CallIDs) != 1 || got.Resolved.CallIDs[0] != "c1" {
		t.Errorf("events %+v, resolved %+v", got.Events, got.Resolved)
	}
	if len(got.Resolved.RelayPorts) != 2 {
		t.Errorf("relay ports %+v", got.Resolved.RelayPorts)
	}
	for _, p := range got.Resolved.RelayPorts {
		if p.Port < 20000 || p.Port > 20255 || p.Relay != "relay-1" || p.Component != "rtp" {
			t.Errorf("relay port %+v", p)
		}
	}
	for _, f := range got.Files {
		if strings.HasPrefix(string(f.Path), "run.json") {
			t.Errorf("files list %s", f.Path)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "run.json.tmp")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("run.json.tmp: %v", err)
	}
}

func TestRunJSONRelaysOutside(t *testing.T) {
	s, err := runSession(t.Context(), m01Deps(t, outsideHost(t)), outsideTopology(t), runDir(t), "r1", m01)
	if err != nil {
		t.Fatal(err)
	}
	// G0a's capture, which has NG requests to both relays.
	argv := []string{"/opt/voip-relay/voip-relay", "run", "--demo-media"}
	var outside []Container
	var want []runjson.Process
	for _, name := range []string{"relay-1", "relay-2"} {
		outside = append(outside, Container{Name: name, Image: "sha256:" + fakeID(RTPengineImage), Argv: argv})
		want = append(want, runjson.Process{Name: runjson.Name(name), Host: "g0a-host", Image: runjson.ImageID("sha256:" + fakeID(RTPengineImage)), Argv: runjson.Texts(argv)})
	}
	r, dir := smokeRunIn(t, func(_ string, in *EvidenceInput) {
		in.Session.Setup.Containers = s.Setup.Containers
		in.Topology.RelaysOutside, in.RelaysOutside = true, outside
	})
	if err := WriteRunJSON(dir, r); err != nil {
		t.Fatalf("WriteRunJSON: %v", err)
	}
	if !reflect.DeepEqual(r.Relays, want) {
		t.Errorf("relays %+v, want %+v", r.Relays, want)
	}
	// The relay's image needs its build inputs as one the run starts does.
	r.Relays[0].Image = runjson.ImageID("sha256:" + fakeID("other"))
	if err := WriteRunJSON(dir, r); err == nil || !strings.Contains(err.Error(), "relays[0].image") {
		t.Errorf("WriteRunJSON with another relay image = %v, want relays[0].image not in build.images", err)
	}
}

// A relay outside whose image the run did not build is recorded with that
// image's pinned reference, its repo digest and its tag as the version.
// Its argv is KubeVoIP's: a script of several lines given to sh -ec.
func TestRunJSONRelayImagePulled(t *testing.T) {
	const ref = "ghcr.io/kubevoip/kubevoip-rtpengine:v0.5.0@sha256:24c144dab013d1a1c0b5ed663391a7d4b0042c5383bb833ad52ddd97f1897a8e"
	id := "sha256:" + fakeID("kubevoip-rtpengine")
	script := "test -n \"$advertised\"\nexec rtpengine --foreground \\\n\t--interface=\"$POD_IP!$advertised\" --listen-ng=0.0.0.0:2223\n"
	r, dir := smokeRunIn(t, func(_ string, in *EvidenceInput) {
		in.Session.Setup.Containers = slices.DeleteFunc(in.Session.Setup.Containers, func(c Container) bool { return c.Name == "dravoip-g0a-relay-1" })
		in.Topology.RelaysOutside = true
		in.RelaysOutside = []Container{{Name: "relay-1", Image: id, Argv: []string{"sh", "-ec", script}}}
		in.RelayImages = []Image{{Name: "kubevoip-rtpengine", Ref: ref, ID: id}}
	})
	if err := WriteRunJSON(dir, r); err != nil {
		t.Fatalf("WriteRunJSON: %v", err)
	}
	f, err := os.Open(filepath.Join(dir, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	got, err := runjson.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(got.Relays, func(p runjson.Process) bool { return p.Name == "relay-1" })
	if i < 0 || !reflect.DeepEqual(got.Relays[i].Argv, []runjson.Text{"sh", "-ec", runjson.Text(script)}) {
		t.Errorf("relays %+v, want relay-1 with sh -ec and the script", got.Relays)
	}
	want := runjson.Image{Name: "kubevoip-rtpengine", Ref: ref, ID: runjson.ImageID(id),
		RepoDigest: "ghcr.io/kubevoip/kubevoip-rtpengine@sha256:24c144dab013d1a1c0b5ed663391a7d4b0042c5383bb833ad52ddd97f1897a8e",
		Upstream:   runjson.Upstream{Version: "v0.5.0"}}
	if i := slices.IndexFunc(r.Build.Images, func(im runjson.Image) bool { return im.ID == want.ID }); i < 0 || !reflect.DeepEqual(r.Build.Images[i], want) {
		t.Errorf("build.images %+v, want it to hold %+v", r.Build.Images, want)
	}
}

func TestRunJSONInvalid(t *testing.T) {
	r, dir := smokeRun(t)
	r.UAs = r.UAs[1:]
	if err := WriteRunJSON(dir, r); err == nil || !strings.Contains(err.Error(), "is not in uas") {
		t.Errorf("WriteRunJSON = %v, want the Validate error", err)
	}
	for _, name := range []string{"run.json", "run.json.tmp"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: %v, want it missing", name, err)
		}
	}
}

// TestRunJSONUAOutputsMissing checks that a run whose callee left no
// outputs, as when its container was killed, still gets a run.json, with
// the callee in uas, its outputs unmeasured and the run check failed, as
// g0run fills it.
func TestRunJSONUAOutputsMissing(t *testing.T) {
	r, dir := smokeRunIn(t, func(dir string, _ *EvidenceInput) {
		if err := os.RemoveAll(filepath.Join(dir, "ua-b/out")); err != nil {
			t.Fatal(err)
		}
	})
	r.Smoke[0] = SmokeChecks([]Check{RunCheck(nil, Session{Problems: EvidenceProblems(r)})})[0]
	if !strings.Contains(r.Smoke[0].Error, "ua-b left no recording") {
		t.Errorf("run check %+v, want it to name ua-b", r.Smoke[0])
	}
	if err := WriteRunJSON(dir, r); err != nil {
		t.Fatal(err)
	}
}

func TestRunJSONKernelDrops(t *testing.T) {
	r, dir := smokeRunIn(t, func(dir string, _ *EvidenceInput) {
		_, st, err := capture.ReadUDP(filepath.Join(dir, "capture/bridge.pcap"))
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, dir, "capture/tcpdump.stderr", evidenceStderr(st.Frames, 16))
	})
	if err := WriteRunJSON(dir, r); err != nil {
		t.Fatal(err)
	}
	if d := r.Captures[0].KernelDrops; d == nil || *d != 16 || len(r.NGRequests) > 0 {
		t.Errorf("kernel drops %v, %d NG requests; want 16 and none", d, len(r.NGRequests))
	}
	want := runjson.SmokeCheck{OK: false, Detail: "void: the capture dropped 16 packets", Error: "not judged"}
	for _, name := range []string{"sip no failure response", "sip no early body", "sip one invite transaction",
		"sip no stray message", "rtp no direct path", "rtp no other relay", "ng other relays"} {
		want.Name = name
		i := slices.IndexFunc(r.Smoke, func(s runjson.SmokeCheck) bool { return s.Name == name })
		if i < 0 {
			t.Errorf("no smoke check %q", name)
			continue
		}
		if r.Smoke[i] != want {
			t.Errorf("smoke check %+v, want %+v", r.Smoke[i], want)
		}
	}
}

func TestRunCheck(t *testing.T) {
	if c := RunCheck(nil, Session{}); c != (Check{Name: "run"}) {
		t.Errorf("RunCheck = %+v", c)
	}
	c := RunCheck(errors.New("start dravoip-g0a-ua-a: exit status 125"), Session{Problems: []string{"image x: build record has ID 1"}})
	if c.Name != "run" || c.Err == nil || !strings.Contains(c.Err.Error(), "exit status 125") || !strings.Contains(c.Err.Error(), "build record") {
		t.Errorf("RunCheck = %+v", c)
	}
	s := SmokeChecks([]Check{c, {Name: "capture drops", Detail: "0 packets dropped by kernel"}})
	if len(s) != 2 || s[0].OK || s[0].Error != strings.ReplaceAll(c.Err.Error(), "\n", "; ") || s[1] != (runjson.SmokeCheck{Name: "capture drops", OK: true, Detail: "0 packets dropped by kernel"}) {
		t.Errorf("SmokeChecks = %+v", s)
	}
}

func TestEvidenceProblems(t *testing.T) {
	r, _ := smokeRun(t)
	if p := EvidenceProblems(r); len(p) > 0 {
		t.Errorf("problems %q of a whole record", p)
	}
	for _, tc := range []struct {
		name   string
		change func(r *runjson.Run)
		want   string
	}{
		{"uas", func(r *runjson.Run) { r.UAs = nil }, "no UA record"},
		{"ua-b's outputs", func(r *runjson.Run) { r.UAs = []runjson.UA{r.UAs[0], {Name: "ua-b"}} }, "ua-b left no recording"},
		{"captures", func(r *runjson.Run) { r.Captures = nil }, "no capture record"},
		{"kamailio", func(r *runjson.Run) { r.Kamailio = nil }, "no Kamailio record"},
	} {
		c := r
		tc.change(&c)
		if p := EvidenceProblems(c); len(p) != 1 || !strings.Contains(p[0], tc.want) {
			t.Errorf("without %s: problems %q, want one naming %q", tc.name, p, tc.want)
		}
	}
}

func TestPortblockRunJSON(t *testing.T) {
	eMin := time.Unix(1764806410, 0).UTC()
	eMax := eMin.Add(500 * time.Microsecond)
	sum := strings.Repeat("ab", 32)
	r, dir := smokeRunIn(t, func(dir string, in *EvidenceInput) {
		if err := os.MkdirAll(filepath.Join(dir, "injections"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "injections/block.readings.txt"), []byte("inject block 1 2\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		in.CaseID, in.Variant, in.Tools = "M20", "port-block", map[string]string{"nftclock": sum}
		if err := os.MkdirAll(filepath.Join(dir, "images/nft-helper"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, dir, "images/nft-helper/sbom.txt", nftHelperSBOM)
		img := Image{Name: "nft-helper", Ref: NftHelperImage, ID: "sha256:" + fakeID(NftHelperImage)}
		if err := json.Unmarshal([]byte(imageLabels(NftHelperImage)), &img.Labels); err != nil {
			t.Fatal(err)
		}
		in.Session.Setup.Images = append(in.Session.Setup.Images, img)
		role := hostRole()
		in.Injections = []runjson.Injection{{ID: "block", Kind: "port-block", Observer: "nftclock", Host: runjson.Name(role),
			Clock: "CLOCK_REALTIME@" + role, Rule: "add rule inet dravoip in drop", Observed: true, EMin: &eMin, EMax: &eMax,
			EMinMain: &eMin, EMaxMain: &eMax, WidthMs: new(0.5), Readings: "block-readings", NFTCounter: &runjson.NFTCounter{After: 7}}}
	})
	if err := WriteRunJSON(dir, r); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(dir, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	got, err := runjson.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	if got.CaseID != "M20" || got.Variant != "port-block" || len(got.Injections) != 1 || got.Events.FaultInjections != 1 ||
		string(got.Build.Tools.Nftclock) != sum {
		t.Errorf("run.json case %s %s, injections %+v, %d fault injections, nftclock %q", got.CaseID, got.Variant,
			got.Injections, got.Events.FaultInjections, got.Build.Tools.Nftclock)
	}
	if !slices.ContainsFunc(got.Files, func(f runjson.File) bool {
		return f.ID == "block-readings" && f.Kind == "observer-readings" && f.Path == "injections/block.readings.txt"
	}) {
		t.Errorf("files %+v lack the readings", got.Files)
	}
	// Since version 2, run.json lists the image, built from packages alone.
	i := slices.IndexFunc(got.Build.Images, func(im runjson.Image) bool { return im.Name == "nft-helper" })
	if i < 0 {
		t.Fatalf("build.images %+v lack the nft-helper", got.Build.Images)
	}
	if im := got.Build.Images[i]; got.SchemaVersion != runjson.SchemaVersion || im.Upstream != (runjson.Upstream{Version: "nftables 1.1.3-1", FromPackages: true}) ||
		im.SBOM != "nft-helper-sbom" || im.ID != runjson.ImageID("sha256:"+fakeID(NftHelperImage)) {
		t.Errorf("schemaVersion %d, nft-helper image %+v", got.SchemaVersion, im)
	}
}

// TestWriteRunJSONWindows writes a run whose steal window lies in the span
// of a judgment that names none: the file names it, as Validate wants.
func TestWriteRunJSONWindows(t *testing.T) {
	f, err := os.Open("../runjson/testdata/g0b-baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := runjson.Decode(f)
	if err = errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	r.Lab.Maintenance = []runjson.Maintenance{{ID: "steal-1", From: r.Start.Add(30 * time.Second), To: r.Start.Add(31 * time.Second),
		Source: "steal-time", Record: "steal-lab-host", Detail: "steal over 0.10 of the lab host's CPU time between samples about 1 s apart"}}
	dir := t.TempDir()
	if err := WriteRunJSON(dir, r); err != nil {
		t.Fatal(err)
	}
	if f, err = os.Open(filepath.Join(dir, "run.json")); err != nil {
		t.Fatal(err)
	}
	got, err := runjson.Decode(f)
	if err = errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	if w := got.Judgments[0].MaintenanceWindows; !slices.Equal(w, []runjson.ID{"steal-1"}) {
		t.Errorf("%s: maintenance windows %v, want [steal-1]", got.Judgments[0].ID, w)
	}
}
