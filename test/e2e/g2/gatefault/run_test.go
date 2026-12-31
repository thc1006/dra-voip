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

package gatefault

import (
	"bytes"
	"encoding/binary"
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

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

func TestReply(t *testing.T) {
	gate := ngstream.Direction{Messages: []ngstream.Message{{Cookie: "e-1", Value: map[string]any{"command": "ping"}},
		{Cookie: "e-2", Value: map[string]any{"command": "offer", "call-id": "x1"}}}}
	rtp := ngstream.Direction{Messages: []ngstream.Message{{Cookie: "e-1", Value: map[string]any{"result": "pong"}},
		{Cookie: "e-2", Value: map[string]any{"result": "ok"}}}}
	// RTPengine's side may come first in a capture that started on the open connection.
	for _, backend := range [][]ngstream.Direction{{gate, rtp}, {rtp, gate}} {
		offer, answer, ok := reply(backend, "x1")
		if !ok || offer.Cookie != "e-2" || answer.Value["result"] != "ok" {
			t.Errorf("reply = %+v, %+v, %v; want e-2 answered ok", offer, answer, ok)
		}
	}
	if _, _, ok := reply([]ngstream.Direction{gate}, "x1"); ok {
		t.Error("reply found an answer RTPengine never sent")
	}
}

func TestPrecondition(t *testing.T) {
	if o := Precondition([]string{"drain/before-close pause", "gate/offer-admitted pause"}, "drain/before-close pause", "gate/offer-admitted pause"); o.Result != "holds" {
		t.Errorf("both hits in order: %+v", o)
	}
	if o := Precondition([]string{"gate/offer-admitted pause", "drain/before-close pause"}, "drain/before-close pause", "gate/offer-admitted pause"); o.Result != "void" {
		t.Errorf("hits out of order: %+v, want void", o)
	}
}

// R answered X's first offer: before the fault hit a later offer, the run
// tested nothing; otherwise it fails. The clocks do not matter.
func TestAnsweredByR(t *testing.T) {
	record := func(k journal.Kind, id, call string) journal.Record {
		return journal.Record{Kind: k, ID: id, CallID: call, Result: map[journal.Kind]string{journal.Reply: "ok"}[k]}
	}
	x := []journal.Record{record(journal.Request, "h-2-11-o", "x1"), record(journal.Reply, "h-2-11-o", "x1")}
	refused := slices.Clone(x)
	refused[1].Result = "error"
	hit := func(id, call string) []journal.Record {
		return []journal.Record{record(journal.Request, id, call), record(journal.Unknown, id, call), record(journal.TombstoneSet, id, call)}
	}
	ended := journal.Record{Kind: journal.Terminated, Result: "gate: NG backend: i/o timeout"}
	back := func(k *Killed) {
		for i := range k.Hold {
			k.Hold[i].At = k.Hold[i].At.Add(-time.Hour)
		}
		for i := range k.Segments {
			k.Segments[i].At = k.Segments[i].At.Add(-time.Hour)
		}
	}
	judges := map[string]func(j []journal.Record, clocksBack bool) []g1.Observation{
		"M16": func(j []journal.Record, clocksBack bool) []g1.Observation {
			l := lost()
			l.Journal = j
			if clocksBack {
				l.Backend[1].Messages[0].At = t0.Add(-time.Hour)
			}
			return m16(l)
		},
		"NG05": func(j []journal.Record, clocksBack bool) []g1.Observation {
			k := killed()
			k.Journal = j
			if clocksBack {
				back(&k)
			}
			return ng05(k)
		},
		"M17": func(j []journal.Record, clocksBack bool) []g1.Observation {
			r := replaced()
			r.Journal = j
			if clocksBack {
				back(&r.Killed)
			}
			return m17(r)
		},
	}
	for name, judge := range judges {
		for _, tc := range []struct {
			name, verdict string
			journal       []journal.Record
		}{
			{"no Unknown", "FAIL", slices.Concat(x, []journal.Record{ended})},
			{"after the fault", "FAIL", slices.Concat(hit("i-2-11-o", "x2"), x, []journal.Record{ended})},
			{"before a later offer of X", "INVALID", slices.Concat(x, hit("h-3-11-o", "x1"), []journal.Record{ended})},
			{"before an offer of another call", "INVALID", slices.Concat(x, hit("i-2-11-o", "x2"), []journal.Record{ended})},
			{"refused before a later offer of X", "INVALID", slices.Concat(refused, hit("h-3-11-o", "x1"), []journal.Record{ended})},
			{"refused after the fault", "FAIL", slices.Concat(hit("i-2-11-o", "x2"), refused, []journal.Record{ended})},
			{"after the fault, asked before it", "FAIL", slices.Concat(x[:1], hit("i-2-11-o", "x2"), x[1:], []journal.Record{ended})},
			{"after its own Unknown", "FAIL", slices.Concat(hit("h-2-11-o", "x1"), x[1:], hit("i-3-11-o", "x2"), []journal.Record{ended})},
			{"before its own Unknown", "FAIL", slices.Concat(x, hit("h-2-11-o", "x1"), []journal.Record{ended})},
			{"before a later delete was Unknown", "FAIL", slices.Concat(x, hit("h-3-11-d", "x1"), []journal.Record{ended})},
		} {
			for _, clocksBack := range []bool{false, true} {
				reason := "Reply for x1"
				if tc.verdict == "INVALID" {
					reason = "the fault did not hit the first offer of call x1"
				}
				v, reasons := verdict(judge(tc.journal, clocksBack)...)
				if v != tc.verdict || !strings.Contains(strings.Join(reasons, "\n"), reason) {
					t.Errorf("%s, %s, clocks back %v: verdict %s %q, want %s with %q", name, tc.name, clocksBack, v, reasons, tc.verdict, reason)
				}
			}
		}
	}
}

// writeJournal writes records to a new journal of size bytes.
func writeJournal(t *testing.T, name string, size int64, records ...journal.Record) {
	t.Helper()
	j, err := journal.Create(name, size)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Reserve(len(records)); err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if err := j.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
}

// Each case reads its journal for that: a kind run whose journal has X
// answered before a later offer is Unknown, or before it is cut.
func TestAnsweredByRKindRun(t *testing.T) {
	for run, judge := range map[string]func(string) ([]g1.Observation, error){"m16": M16, "ng05": NG05, "m17": M17} {
		dir := kindRun(t, run)
		x, err := ReadLine(filepath.Join(dir, "x-call-id"))
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Join(dir, "ng.journal")
		records := []journal.Record{{Kind: journal.Request, ID: "h-2-1-o", CallID: x},
			{Kind: journal.Reply, ID: "h-2-1-o", CallID: x, Result: "ok"}, {Kind: journal.Unknown, ID: "h-3-1-o", CallID: x}}
		for n, want := range map[int]string{3: "the fault did not hit the first offer of call " + x, 2: "the fault may have hit an offer after the first of call " + x} {
			if err := os.Remove(name); err != nil {
				t.Fatal(err)
			}
			writeJournal(t, name, 1<<14, records[:n]...)
			obs, err := judge(dir)
			if err != nil || obs[0].Result != "void" || !strings.Contains(fmt.Sprint(obs[0].Reasons), want) {
				t.Errorf("%s, %d records: %+v, %v; want gatefault-hits void with %q", run, n, obs, err, want)
			}
		}
		if run != "m16" {
			continue
		}
		// The lost reply ends R whichever offer it was of.
		rewrite(t, filepath.Join(dir, "node.log"), `"from":"Serving","to":"Quarantined"`, `"from":"Serving","to":"Cleaning"`)
		if obs, _ := judge(dir); !slices.Contains(kinds(obs), "m16-quarantined fail") {
			t.Errorf("m16, R's block cleaned: %q, want m16-quarantined fail", kinds(obs))
		}
	}
}

// A cut x-call-id voids the rows that need X, and is an error beside the
// rows. It hides no violation that another file shows, from from to to.
func TestCutCallID(t *testing.T) {
	t.Parallel()
	const cleaned = `"from":"Serving","to":"Cleaning"`
	for _, tc := range []struct {
		run            string
		judge          func(string) ([]g1.Observation, error)
		rows           []string // that need X
		file, from, to string
		failed         string
	}{
		{"m10", M10, []string{"m10-held", "m10-refused", "m10-barrier"}, "gate.pcap", "-18626-2-d13:", "-18626-2-x13:", "m10-barrier"},
		{"m11", M11, []string{"m11-held", "m11-one-point"}, "rtpengine-argv", "rtpengine", "rtpengine --max-sessions=1", "m11-one-point"},
		{"m16", M16, []string{"m16-gate-ends", "m16-journal"}, "node.log", `"from":"Serving","to":"Quarantined"`, cleaned, "m16-quarantined"},
		{"m17", M17, []string{"m17v2-ends"}, "node.log", `"from":"Serving","to":"Quarantined"`, cleaned, "m17v2-quarantined"},
		{"ng05", NG05, []string{"ng05-ended"}, "node.log", `"from":"Serving","to":"Quarantined"`, cleaned, "ng05-quarantined"},
	} {
		dir := kindRun(t, tc.run)
		obs, err := tc.judge(dir)
		if err != nil {
			t.Fatalf("%s: %v", tc.run, err)
		}
		want := kinds(obs)
		for i, w := range want {
			if kind, _, _ := strings.Cut(w, " "); slices.Contains(tc.rows, kind) {
				want[i] = kind + " void"
			}
		}
		file := filepath.Join(dir, "x-call-id")
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, size := range []int{len(b) - 1, len(b) - 2, 0} {
			if err := os.Truncate(file, int64(size)); err != nil {
				t.Fatal(err)
			}
			obs, err := tc.judge(dir)
			if got := kinds(obs); !slices.Equal(got, want) || err == nil || !strings.Contains(err.Error(), "x-call-id is cut") {
				t.Errorf("%s, %d of the %d bytes of x-call-id: %q, %v; want %q and an error that it is cut", tc.run, size, len(b), got, err, want)
			}
		}
		rewrite(t, filepath.Join(dir, tc.file), tc.from, tc.to)
		if obs, _ := tc.judge(dir); !slices.Contains(kinds(obs), tc.failed+" fail") {
			t.Errorf("%s, x-call-id cut and %s changed: %q, want %s fail", tc.run, tc.file, kinds(obs), tc.failed)
		}
	}
}

// A cut r-block voids the row that needs R's block, and is an error beside
// the rows. It hides no violation that another file shows, in tc.file.
func TestCutBlock(t *testing.T) {
	t.Parallel()
	const none = `{"kind": "List", "items":[]}`
	for _, tc := range []struct {
		run              string
		judge            func(string) ([]g1.Observation, error)
		row              string // that needs the block
		file, text, fail string
	}{
		{"m11", M11, "m11-held", "rtpengine-argv", "rtpengine --max-sessions=1", "m11-one-point"},
		{"m16", M16, "m16-quarantined", "quarantines.json", none, "m16-quarantined"},
		{"m17", M17, "m17v2-quarantined", "quarantines.json", none, "m17v2-quarantined"},
		{"m17bc", M17BeforeChild, "m17bc-quarantined", "quarantines.json", none, "m17bc-quarantined"},
		{"ng05", NG05, "ng05-quarantined", "quarantines.json", none, "ng05-quarantined"},
	} {
		dir := kindRun(t, tc.run)
		obs, err := tc.judge(dir)
		if err != nil {
			t.Fatalf("%s: %v", tc.run, err)
		}
		want := kinds(obs)
		want[slices.Index(want, tc.row+" holds")] = tc.row + " void"
		file := filepath.Join(dir, "r-block")
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, size := range []int{len(b) - 1, len(b) - 2, 0} {
			if err := os.Truncate(file, int64(size)); err != nil {
				t.Fatal(err)
			}
			obs, err := tc.judge(dir)
			if got := kinds(obs); !slices.Equal(got, want) || err == nil || !strings.Contains(err.Error(), "r-block is cut") {
				t.Errorf("%s, %d of the %d bytes of r-block: %q, %v; want %q and an error that it is cut", tc.run, size, len(b), got, err, want)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, tc.file), []byte(tc.text), 0o600); err != nil {
			t.Fatal(err)
		}
		if obs, _ := tc.judge(dir); !slices.Contains(kinds(obs), tc.fail+" fail") {
			t.Errorf("%s, r-block cut and %s changed: %q, want %s fail", tc.run, tc.file, kinds(obs), tc.fail)
		}
	}
}

// The Pod of another run voids what is read from it. Neither it nor a cut
// r-claim.json hides that R's block was cleaned, or fails a run that passed.
func TestOtherPod(t *testing.T) {
	t.Parallel()
	const quarantined = `"from":"Serving","to":"Quarantined"`
	for run, judge := range Judges {
		name := map[string]string{"M10": "m10", "M11": "m11", "M16": "m16", "M17": "m17", "M17/before-child": "m17bc", "NG05": "ng05"}[run]
		if name == "" {
			continue // NG09 and NG10 are M10's and M16's
		}
		for file, tc := range map[string]struct{ from, to, why string }{
			"relay-pod.json": {`"uid": "`, `"uid": "0`, "is of Pod "},
			"r-claim.json":   {`"status":`, "", "r-claim.json: "},
		} {
			dir, ends := kindRun(t, name), name != "m10" && name != "m11"
			rewrite(t, filepath.Join(dir, file), tc.from, tc.to)
			if ends && file == "relay-pod.json" {
				rewrite(t, filepath.Join(dir, file), `"terminated": {`, `"running": {`)
			}
			obs, err := judge(dir)
			if err != nil {
				t.Fatalf("%s, %s: %v", run, file, err)
			}
			last := obs[len(obs)-1]
			if v, reasons := verdict(obs...); v != "INVALID" || last.Kind != "gatefault-pod" || !strings.Contains(fmt.Sprint(last.Reasons), tc.why) {
				t.Errorf("%s, %s changed: verdict %s %q, want INVALID and gatefault-pod void with %q", run, file, v, reasons, tc.why)
			}
			if !ends {
				continue
			}
			rewrite(t, filepath.Join(dir, "node.log"), quarantined, `"from":"Serving","to":"Cleaning"`)
			if obs, _ := judge(dir); !slices.ContainsFunc(obs, func(o g1.Observation) bool { return o.Result == "fail" && strings.HasSuffix(o.Kind, "-quarantined") }) {
				t.Errorf("%s, %s changed, block cleaned: %q, want its quarantined row fail", run, file, kinds(obs))
			}
		}
	}
}

// Common reads the files the driver took out of the image.
func TestCommon(t *testing.T) {
	dir := t.TempDir()
	for name, b := range map[string][]byte{"image/sbom.txt": nil, "image/digest": []byte("sha256:4c2c\n"),
		"commit": []byte("eafcf2f30c1d\n"), "leaked-faults": []byte("worker-b /var/lib/dra-voip/journal/9f2e/faults.json\n")} {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	linkTestBinary(t, filepath.Join(dir, "image", "voip-relay"))
	obs, err := Common(dir, "localhost/x@sha256:4c2c")
	if err != nil || len(obs) != 2 {
		t.Fatalf("Common = %+v, %v", obs, err)
	}
	// go test stamps no commit into the test binary, with or without the tag.
	if obs[0].Kind != "gatefault-image" || obs[0].Result != "void" || !strings.Contains(fmt.Sprint(obs[0].Reasons), `built from commit ""`) {
		t.Errorf("image observation %+v", obs[0])
	}
	if obs[1].Kind != "gatefault-leak" || obs[1].Result != "void" || !strings.Contains(string(obs[1].Reasons[0]), "9f2e/faults.json") {
		t.Errorf("leak observation %+v", obs[1])
	}
	if _, err := Common(t.TempDir(), ""); err == nil {
		t.Error("Common read an empty directory without an error")
	}
}

// The relay container runs RTPengine's image; the install container
// copied voip-relay from the faults image into it.
func TestInstalled(t *testing.T) {
	var p corev1.Pod
	p.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "install", ImageID: "localhost:43747/dra-voip/voip-relay-faults@sha256:2c86"}}
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "relay", ImageID: "localhost:43747/dra-voip/rtpengine@sha256:f4ca"}}
	if got := Installed(p); got != "localhost:43747/dra-voip/voip-relay-faults@sha256:2c86" {
		t.Errorf("Installed = %q, want the install container's image", got)
	}
	if got := Installed(corev1.Pod{}); got != "" {
		t.Errorf("Installed of a Pod without containers = %q, want empty", got)
	}
}

// A capture cut inside a record, as a killed tcpdump can leave it.
func TestReadSegmentsCut(t *testing.T) {
	dir := t.TempDir()
	// The pcap file header, then a record header and 10 of its 60 bytes.
	b := binary.LittleEndian.AppendUint32(nil, 0xa1b2c3d4)
	for _, v := range []any{uint16(2), uint16(4), uint32(0), uint32(0), uint32(262144), uint32(1), uint32(1766051000), uint32(0), uint32(60), uint32(60)} {
		b, _ = binary.Append(b, binary.LittleEndian, v)
	}
	if err := os.WriteFile(filepath.Join(dir, "backend.pcap"), append(b, make([]byte, 10)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readSegments(dir); err == nil || !strings.Contains(err.Error(), "ends inside a record") {
		t.Errorf("readSegments = %v, want the cut record", err)
	}
}

// A count of dropped packets is an error beside all the messages.
func TestCountedBackend(t *testing.T) {
	dir := kindRun(t, "m11")
	want, err := CountedBackend(dir)
	if err != nil {
		t.Fatal(err)
	}
	counts := "tcpdump: listening on lo\n141 packets captured\n143 packets received by filter\n2 packets dropped by kernel\n"
	if err := os.WriteFile(filepath.Join(dir, "backend.pcap.stderr"), []byte(counts), 0o600); err != nil {
		t.Fatal(err)
	}
	if dirs, err := CountedBackend(dir); err == nil || !reflect.DeepEqual(dirs, want) {
		t.Errorf("CountedBackend = %d directions, %v; want the same messages and the drops", len(dirs), err)
	}
}

// The error is kept with a published verdict, and dir is a path on the host.
func TestCountedBackendMasked(t *testing.T) {
	dir := kindRun(t, "m11")
	if err := os.Remove(filepath.Join(dir, "backend.pcap")); err != nil {
		t.Fatal(err)
	}
	if _, err := CountedBackend(dir); err == nil || !strings.Contains(err.Error(), "backend.pcap") || strings.Contains(err.Error(), dir) {
		t.Errorf("CountedBackend without the capture: %v, want an error that names it without %s", err, dir)
	}
}

// Without the frame of the gate's second command, but with a count that
// fits, the bytes missing inside the connection are the error, beside the
// messages before and after them.
func TestBackendGap(t *testing.T) {
	dir := kindRun(t, "m11")
	name := filepath.Join(dir, "backend.pcap")
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	for at, n := 24, 0; at < len(b); {
		end := at + 16 + int(binary.LittleEndian.Uint32(b[at+8:]))
		if bytes.Contains(b[at:end], []byte("7:command")) {
			n++
		}
		if n == 2 {
			b = slices.Delete(b, at, end)
			break
		}
		at = end
	}
	if err := os.WriteFile(name, b, 0o600); err != nil {
		t.Fatal(err)
	}
	rewrite(t, name+".stderr", "141 packets captured\n282", "140 packets captured\n280")
	dirs, err := CountedBackend(dir)
	if err == nil {
		t.Error("CountedBackend = nil error, want the missed bytes")
	}
	var sent []any
	for _, d := range dirs {
		for _, m := range d.Messages {
			sent = append(sent, m.Value["command"])
		}
	}
	for _, want := range []any{"offer", "delete"} {
		if !slices.Contains(sent, want) {
			t.Errorf("CountedBackend gives no %s, which the capture has", want)
		}
	}
}

// A frame that the snaplen cut is an error too, beside the messages in
// the others.
func TestCountedBackendTruncated(t *testing.T) {
	dir := kindRun(t, "m11")
	want, err := CountedBackend(dir)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "backend.pcap")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, pcaptest.SnapLast(b), 0o600); err != nil {
		t.Fatal(err)
	}
	if dirs, err := CountedBackend(dir); err == nil || !reflect.DeepEqual(dirs, want) {
		t.Errorf("CountedBackend = %d directions, %v; want the same messages and the cut frame", len(dirs), err)
	}
}

// kindRun copies testdata/name, the files a kind run of the driver left,
// into a new directory. All but m10 and m11 have a backend.pcap.stderr
// written by hand. It puts the test binary in place of the faults image's
// voip-relay, writes the claim that R's Pod owned, and returns the directory.
func kindRun(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", name))); err != nil {
		t.Fatal(err)
	}
	// testdata keeps only the journal's start, before its zeros.
	if err := os.Truncate(filepath.Join(dir, "ng.journal"), journal.Size); err != nil {
		t.Fatal(err)
	}
	var pod corev1.Pod
	if err := g2.ReadJSON(dir, "relay-pod.json", &pod); err != nil {
		t.Fatal(err)
	}
	_, digest, _ := strings.Cut(Installed(pod), "@")
	claim, err := json.Marshal(resourceapi.ResourceClaim{
		ObjectMeta: metav1.ObjectMeta{Name: *pod.Status.ResourceClaimStatuses[0].ResourceClaimName, CreationTimestamp: pod.CreationTimestamp,
			OwnerReferences: []metav1.OwnerReference{{UID: pod.UID, Controller: new(true)}}},
		Status: resourceapi.ResourceClaimStatus{Allocation: &resourceapi.AllocationResult{Devices: resourceapi.DeviceAllocationResult{
			Results: []resourceapi.DeviceRequestAllocationResult{{Pool: pod.Spec.NodeName}}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{"r-claim.json": claim, "image/sbom.txt": nil, "image/digest": []byte(digest + "\n"), "commit": []byte("c0ffee\n")} {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	linkTestBinary(t, filepath.Join(dir, "image", "voip-relay"))
	return dir
}

// linkTestBinary makes path a link to the test binary, which is too large
// to copy for each test.
func linkTestBinary(t *testing.T, path string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, path); err != nil {
		t.Fatal(err)
	}
}

// kinds returns each observation's kind and result.
func kinds(obs []g1.Observation) []string {
	var s []string
	for _, o := range obs {
		s = append(s, o.Kind+" "+string(o.Result))
	}
	return s
}

var errJournalCut = errors.New("journal cut")

// A journal that is missing or cut voids the rows that read it, but hides
// no violation that another file shows, in tc.file with text.
func TestCutJournal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		judge      func(string) ([]g1.Observation, error)
		rows       []string // that read the journal
		file, text string
		failed     string // the row that text fails
	}{
		{"m10", M10, []string{"m10-refused", "m10-barrier"}, "gate.pcap", "the relay drain?", "m10-refused"},
		{"m11", M11, []string{"m11-held", "m11-one-point"}, "rtpengine-argv", "rtpengine --max-sessions=1", "m11-one-point"},
		{"m16", M16, []string{"m16-gate-ends", "m16-journal"}, "quarantines.json", `{"kind": "List", "items":[]}`, "m16-quarantined"},
		{"m17", M17, []string{"m17v2-ends"}, "quarantines.json", `{"kind": "List", "items":[]}`, "m17v2-quarantined"},
		{"m17bc", M17BeforeChild, []string{"m17bc-refused"}, "quarantines.json", `{"kind": "List", "items":[]}`, "m17bc-quarantined"},
		{"ng05", NG05, []string{"ng05-ended"}, "quarantines.json", `{"kind": "List", "items":[]}`, "ng05-quarantined"},
	} {
		dir := kindRun(t, tc.name)
		file := filepath.Join(dir, "ng.journal")
		judged := func(name string) []string {
			t.Helper()
			obs, err := tc.judge(dir)
			if err != nil {
				t.Fatalf("%s, %s: %v", tc.name, name, err)
			}
			return kinds(obs)
		}
		check := func(name string) []string {
			t.Helper()
			if err := os.Truncate(file, journal.Size); err != nil {
				t.Fatal(err)
			}
			whole := judged(name)
			want := slices.Clone(whole)
			for i, w := range want {
				if kind, ok := strings.CutSuffix(w, " holds"); ok && slices.Contains(tc.rows, kind) {
					want[i] = kind + " void"
				}
			}
			// 4096 bytes have all the records, 100 not the first.
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range []int64{4096, 100, 0, -1} {
				if n < 0 {
					err = os.Remove(file)
				} else {
					err = os.Truncate(file, n)
				}
				if err != nil {
					t.Fatal(err)
				}
				if got := judged(name); !slices.Equal(got, want) {
					t.Errorf("%s, %s, %d bytes of the journal: %q, want %q", tc.name, name, n, got, want)
				}
			}
			if err := os.WriteFile(file, b[:4096], 0o600); err != nil {
				t.Fatal(err)
			}
			return whole
		}
		check("as run")
		if tc.name == "m10" {
			rewrite(t, filepath.Join(dir, tc.file), "the relay drains", tc.text)
		} else if err := os.WriteFile(filepath.Join(dir, tc.file), []byte(tc.text), 0o600); err != nil {
			t.Fatal(err)
		}
		if whole := check(tc.failed + " failed"); !slices.Contains(whole, tc.failed+" fail") {
			t.Errorf("%s with %s changed: %q, want %s fail", tc.name, tc.file, whole, tc.failed)
		}
	}
}

// cutLast takes the last byte off file.
func cutLast(file string) error {
	fi, err := os.Stat(file)
	if err != nil {
		return err
	}
	return os.Truncate(file, fi.Size()-1)
}

// Without its hits a run of M10 or M11 is INVALID, unless it has a
// violation, which fails it.
func TestHits(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		judge   func(string) ([]g1.Observation, error)
		violate func(t *testing.T, dir string)
	}{
		{"m10", M10, func(t *testing.T, dir string) {
			rewrite(t, filepath.Join(dir, "relay-R.log"), "time=2026-12-25T13:55:35.406Z level=INFO msg=drained ", "time=2026-12-25T13:54:21.000Z level=INFO msg=drained ")
		}},
		{"m11", M11, func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "rtpengine-argv"), []byte("rtpengine --max-sessions=10\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		for _, tc := range []struct {
			name   string
			mod    func(file string) error
			reason string
		}{
			{"whole", func(string) error { return nil }, ""},
			{"no file", os.Remove, "gatefault-hits: open ./fault-hits.log: no such file"},
			{"another hit", func(f string) error { return os.WriteFile(f, []byte("gate/offer-reply-lost drop\n"), 0o600) },
				`gatefault-hits: fault-hits.log has ["gate/offer-reply-lost drop"], want [`},
			{"cut", cutLast, "gatefault-hits: ./fault-hits.log is cut"},
		} {
			for _, want := range []string{"INVALID", "FAIL"} {
				t.Run(c.name+" "+tc.name+" "+want, func(t *testing.T) {
					dir := kindRun(t, c.name)
					if err := tc.mod(filepath.Join(dir, "fault-hits.log")); err != nil {
						t.Fatal(err)
					}
					if want == "FAIL" {
						c.violate(t, dir)
					}
					obs, err := c.judge(dir)
					if err != nil {
						t.Fatal(err)
					}
					// The test binary voids gatefault-image, so no run passes.
					v, reasons := verdict(obs...)
					if v != want || want == "INVALID" && !strings.Contains(strings.Join(reasons, "\n"), tc.reason) {
						t.Errorf("verdict %s %q, want %s with %q", v, reasons, want, tc.reason)
					}
				})
			}
		}
	}
}

// kindJudges are the judges of the kind runs in testdata.
var kindJudges = map[string]func(string) ([]g1.Observation, error){"m16": M16, "ng05": NG05, "m17": M17, "m17bc": M17BeforeChild}

// R ended with a termination record. Without a quarantine the run fails,
// also when neither fault-hits.log, hold.log nor ss shows the fault.
func TestUnquarantined(t *testing.T) {
	for run, judge := range kindJudges {
		dir := kindRun(t, run)
		for name, text := range map[string]string{"fault-hits.log": "", "hold.log": "", "ss-backend-squat.txt": "", "quarantines.json": `{"kind": "List", "items":[]}`} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		obs, err := judge(dir)
		if err != nil {
			t.Fatal(err)
		}
		if v, reasons := verdict(obs...); v != "FAIL" || !strings.Contains(strings.Join(reasons, "\n"), "has no BlockQuarantine") {
			t.Errorf("%s: verdict %s %q, want FAIL with no BlockQuarantine", run, v, reasons)
		}
	}
}

// Without a whole list of the BlockQuarantines only the row that needs it is
// void. What the other files show still fails the run.
func TestNoQuarantineList(t *testing.T) {
	t.Parallel()
	rows := map[string]string{"m16": "m16-quarantined", "ng05": "ng05-quarantined", "m17": "m17v2-quarantined", "m17bc": "m17bc-quarantined"}
	for run, judge := range kindJudges {
		dir := kindRun(t, run)
		obs, err := judge(dir)
		if err != nil {
			t.Fatal(err)
		}
		row := rows[run]
		want := kinds(obs)
		want[slices.Index(want, row+" holds")] = row + " void"
		list := filepath.Join(dir, "quarantines.json")
		check := func(name string, want []string) {
			t.Helper()
			obs, err := judge(dir)
			if got := kinds(obs); !slices.Equal(got, want) || err != nil {
				t.Errorf("%s, %s: %q, %v; want %q", run, name, got, err, want)
			}
			if s := fmt.Sprint(obs); strings.Contains(s, list) {
				t.Errorf("%s, %s: the reasons name the run's directory: %s", run, name, s)
			}
		}
		whole, err := os.ReadFile(list)
		if err != nil {
			t.Fatal(err)
		}
		noKind := strings.Replace(string(whole), `"kind": "List"`, `"kind": ""`, 1)
		if noKind == string(whole) {
			t.Fatalf("%s: quarantines.json has no kind List", run)
		}
		for _, text := range []string{noKind, "{}", `{"items": null}`, `{"items": [`, ""} {
			if err := os.WriteFile(list, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			check(fmt.Sprintf("list %q", text), want)
		}
		if err := os.Remove(list); err != nil {
			t.Fatal(err)
		}
		check("no list", want)
		rewrite(t, filepath.Join(dir, "node.log"), `"from":"Serving","to":"Quarantined"`, `"from":"Serving","to":"Cleaning"`)
		want[slices.Index(want, row+" void")] = row + " fail"
		check("no list and the block cleaned", want)
	}
}

// A file of R's end that is missing or cut voids the rows that need it. What
// the other files show still fails the run.
func TestKeptMissing(t *testing.T) {
	t.Parallel()
	ends := []string{"m16-gate-ends", "ng05-ended", "m17v2-ends", "m17bc-refused"}
	quarantined := []string{"m16-quarantined", "ng05-quarantined", "m17v2-quarantined", "m17bc-quarantined"}
	for _, tc := range []struct {
		files []string
		rows  []string
	}{
		{[]string{"relay-pod.json"}, append(ends, "gatefault-pod")},
		{[]string{"relay-pod.json", "r-claim.json"}, slices.Concat(ends, quarantined, []string{"gatefault-pod"})},
		{[]string{"node.log"}, append(quarantined, "m17bc-refused")},
		{[]string{"slices-watch.json"}, quarantined},
		{[]string{"claims-watch.json"}, quarantined},
		{[]string{"reuse-missed.txt"}, quarantined},
	} {
		for run, judge := range kindJudges {
			for _, cut := range []bool{false, true} {
				dir := kindRun(t, run)
				obs, err := judge(dir)
				if err != nil {
					t.Fatal(err)
				}
				want := kinds(obs)
				for i, w := range want {
					if kind, _, _ := strings.Cut(w, " "); slices.Contains(tc.rows, kind) {
						want[i] = kind + " void"
					}
				}
				for _, name := range tc.files {
					file := filepath.Join(dir, name)
					fi, err := os.Stat(file)
					if err == nil && cut {
						err = os.Truncate(file, fi.Size()/2)
					} else if err == nil {
						err = os.Remove(file)
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				obs, err = judge(dir)
				if got := kinds(obs); !slices.Equal(got, want) || err != nil {
					t.Errorf("%s, %q gone, cut %v: %q, %v; want %q", run, tc.files, cut, got, err, want)
				}
				if s := fmt.Sprint(obs); strings.Contains(s, dir) {
					t.Errorf("%s, %q gone, cut %v: the reasons name the run's directory: %s", run, tc.files, cut, s)
				}
				if tc.files[0] == "node.log" {
					err = os.WriteFile(filepath.Join(dir, "quarantines.json"), []byte(`{"kind": "List", "items":[]}`), 0o600)
				} else {
					rewrite(t, filepath.Join(dir, "node.log"), `"from":"Serving","to":"Quarantined"`, `"from":"Serving","to":"Cleaning"`)
				}
				if err != nil {
					t.Fatal(err)
				}
				if obs, _ := judge(dir); !slices.ContainsFunc(kinds(obs), func(k string) bool { return strings.HasSuffix(k, "-quarantined fail") }) {
					t.Errorf("%s, %q gone, cut %v, and R's block not quarantined: %q, want its row to fail", run, tc.files, cut, kinds(obs))
				}
			}
		}
	}
}

// Without one of these files a run is void, and the rows that need it too.
// What the other files show still fails it.
func TestMissingFile(t *testing.T) {
	t.Parallel()
	for file, rows := range map[string][]string{
		"hold.log":             {"ng05-held", "ng05-no-stale-command", "m17v2-held", "m17v2-replaced", "m17v2-no-stale", "m17bc-squatter"},
		"backend-port":         {"ng05-written", "ng05-no-stale-command", "m17v2-written", "m17v2-replaced", "m17v2-no-stale", "m17bc-squatter", "m17bc-refused"},
		"relay-R.log":          {"ng05-ended", "m17v2-ends", "m17bc-refused"},
		"squatter.log":         {"m17v2-replaced", "m17v2-no-accept", "m17bc-squatter"},
		"ss-backend-squat.txt": {"m17v2-replaced", "m17bc-squatter"},
		"leaked-faults":        {"gatefault-image", "gatefault-leak"},
	} {
		for run, judge := range kindJudges {
			dir := kindRun(t, run)
			obs, err := judge(dir)
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			for _, w := range kinds(obs) {
				kind, _, _ := strings.Cut(w, " ")
				switch {
				case !slices.Contains(rows, kind):
					want = append(want, w)
				case file != "leaked-faults": // Common gives no row
					want = append(want, kind+" void")
				}
			}
			if err := os.Remove(filepath.Join(dir, file)); errors.Is(err, fs.ErrNotExist) {
				continue // not of this run
			} else if err != nil {
				t.Fatal(err)
			}
			obs, err = judge(dir)
			if got := kinds(obs); !slices.Equal(got, want) || err == nil || !strings.Contains(err.Error(), file) {
				t.Errorf("%s without %s: %q, %v; want %q and an error that names it", run, file, got, err, want)
			}
			rewrite(t, filepath.Join(dir, "node.log"), `"from":"Serving","to":"Quarantined"`, `"from":"Serving","to":"Cleaning"`)
			if obs, _ := judge(dir); !slices.ContainsFunc(kinds(obs), func(k string) bool { return strings.HasSuffix(k, "-quarantined fail") }) {
				t.Errorf("%s without %s, and R's block cleaned: %q, want its row to fail", run, file, kinds(obs))
			}
		}
	}
}

// A line of squatter.log that is no event, or that is cut, hides no
// connection beside it.
func TestM17BadSquatterLine(t *testing.T) {
	dir := kindRun(t, "m17")
	file := filepath.Join(dir, "squatter.log")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for tail, want := range map[string]string{"x\n": "m17v2-no-accept void", "# pid 1": "m17v2-no-accept void", "accept 17": "m17v2-no-accept fail", "x\naccept 1797740502 127.0.0.1:40001 3\n": "m17v2-no-accept fail"} {
		if err := os.WriteFile(file, append(bytes.Clone(b), tail...), 0o600); err != nil {
			t.Fatal(err)
		}
		if obs, err := M17(dir); err == nil || !slices.Contains(kinds(obs), want) {
			t.Errorf("squatter.log with %q: %q, %v; want %s and an error", tail, kinds(obs), err, want)
		}
	}
}

// A lab run whose fault did not hit, or whose fault-hits.log is missing, is
// INVALID, and a violation that needs no fault still fails it.
func TestHitsBesideCalls(t *testing.T) {
	t.Parallel()
	for run, judge := range kindJudges {
		for _, tc := range []struct {
			name, reason string
			mod          func(file string) error
		}{
			{"no file", "gatefault-hits: open ./fault-hits.log: no such file", os.Remove},
			{"no hit", "gatefault-hits: fault-hits.log has [], want [", func(f string) error { return os.Truncate(f, 0) }},
			{"cut", "gatefault-hits: ./fault-hits.log is cut", cutLast},
			{"another hit", `gatefault-hits: fault-hits.log has ["drain/before-close pause"], want [`, func(f string) error {
				return os.WriteFile(f, []byte("drain/before-close pause\n"), 0o600)
			}},
		} {
			for _, port := range []int{1202, 1300} {
				dir := kindRun(t, run)
				if err := tc.mod(filepath.Join(dir, "fault-hits.log")); err != nil {
					t.Fatal(err)
				}
				obs, err := judge(dir)
				if err != nil {
					t.Fatal(err)
				}
				// Calls has a run of its own call, c1. At port 1300 the callee's
				// SDP is in no block.
				c := passed()
				c.sent = port
				c.write(t, dir)
				want, reason := "INVALID", tc.reason
				if port == 1300 {
					want, reason = "FAIL", "the callee got audio"
				}
				v, reasons := verdict(append(obs, Calls(dir))...)
				if v != want || !strings.Contains(strings.Join(reasons, "\n"), reason) {
					t.Errorf("%s, %s, port %d: verdict %s %q, want %s with %q", run, tc.name, port, v, reasons, want, reason)
				}
			}
		}
	}
}
