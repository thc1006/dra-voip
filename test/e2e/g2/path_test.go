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
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// run is a run of the path case that passes: a call of Call-ID c1 through
// the relay of epoch e1 on block b0 of node w1, drained after it.
type run struct {
	eos            v1alpha1.EndpointOwnershipList
	re             v1alpha1.RelayEpoch
	bqs            v1alpha1.BlockQuarantineList
	record         []events.Event
	journal        []journal.Record
	caller, callee string                      // the pjsua logs
	heard          map[string]string           // whose tone each UA recorded
	recorded       time.Duration               // of each recording
	relayLogs      map[string]string           // RTPengine's log, by relay
	others         map[string][]journal.Record // the other relays' journals, by relay
	unsealed       bool                        // no drain sealed the journal
}

func passing() run {
	block := func(name string, first, gate, backend int64, set int32) v1alpha1.BlockEntry {
		return v1alpha1.BlockEntry{Name: name, AdvertisedIP: "10.89.0.3", MediaFirst: first, MediaLast: first + 255,
			GateIngress: v1alpha1.ListenerSpec{Port: int32(gate)}, RelayBackend: v1alpha1.ListenerSpec{Port: int32(backend)}, KamailioSetID: set}
	}
	ready, _ := json.Marshal(map[string]string{"epoch": "e1", "block": "b0"})
	invite := "INVITE sip:ua-b@10.89.0.222 SIP/2.0"
	return run{
		eos: v1alpha1.EndpointOwnershipList{Items: []v1alpha1.EndpointOwnership{{ObjectMeta: metav1.ObjectMeta{Name: "demo.10.89.0.3"},
			Spec: v1alpha1.EndpointOwnershipSpec{Blocks: []v1alpha1.BlockEntry{block("b0", 1024, 16500, 27100, 5000), block("b1", 1300, 16501, 27101, 5101)}}}}},
		re: v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: "re-1"}, Spec: v1alpha1.RelayEpochSpec{Node: "w1", Block: "b0", Epoch: "e1"},
			Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: "Ended", EndReason: "PlannedEnd"}}},
		record: []events.Event{{Kind: "epoch-ready", Data: ready}, moved("b0", "Serving", "Draining"), moved("b0", "Draining", "Cleaning"),
			moved("b0", "Cleaning", "Cooling"), moved("b0", "Cooling", "Available")},
		journal:  []journal.Record{{Kind: journal.Request, ID: "k1", CallID: "c1"}, {Kind: journal.Reply, ID: "k1", CallID: "c1", Result: "ok"}},
		caller:   logged("TX", invite, "c1", "2 INVITE", "10.89.0.221", 4000) + logged("RX", "SIP/2.0 200 OK", "c1", "2 INVITE", "10.89.0.3", 1100),
		callee:   logged("RX", invite, "c1", "5 INVITE", "10.89.0.3", 1102),
		heard:    map[string]string{"ua-a": "ua-b", "ua-b": "ua-a"},
		recorded: PathCall.Duration,
	}
}

// write lays r out in a new directory as path.sh does. A journal of nil
// and a UA that recorded "" leave no file.
func (r run) write(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	file := func(name string, b []byte) {
		t.Helper()
		must(os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755))
		must(os.WriteFile(filepath.Join(dir, name), b, 0o644))
	}
	// kubectl prints an empty list as [].
	r.bqs = quarantineList(r.bqs.Items)
	for name, v := range map[string]any{"endpointownerships.json": r.eos, "relayepoch.json": r.re, "blockquarantines.json": r.bqs} {
		b, err := json.Marshal(v)
		must(err)
		file(name, b)
	}
	var lines bytes.Buffer
	for _, e := range r.record {
		must(json.NewEncoder(&lines).Encode(e))
	}
	file("summary/node-w1-events.jsonl", lines.Bytes())
	var log bytes.Buffer
	for line := range bytes.Lines(lines.Bytes()) {
		log.WriteString(events.Prefix + string(line))
	}
	file("summary/node-w1.log", log.Bytes())
	for relay, log := range r.relayLogs {
		file("summary/relay-"+relay+".log", []byte(log))
	}
	file("call/ua-a/out/pjsua.log", []byte(r.caller))
	file("call/ua-b/out/pjsua.log", []byte(r.callee))
	for ua, of := range r.heard {
		if of == "" {
			continue
		}
		u, err := topology.G0a().UA(of)
		must(err)
		must(os.MkdirAll(filepath.Join(dir, "call", ua, "out"), 0o755))
		must(wav.Write(filepath.Join(dir, "call", ua, "out/rec.wav"), 8000, tone.Sine(tone.Frequencies[u.Tone], g0a.ToneAmplitude, 0, 8000, int(r.recorded*8000/time.Second))))
	}
	for relay, rs := range r.others {
		j, err := journal.Create(filepath.Join(dir, "ng-"+relay+".journal"), journal.Size)
		must(err)
		must(j.Reserve(len(rs)))
		for _, rec := range rs {
			must(j.Append(rec))
		}
		must(j.Close())
	}
	if r.journal == nil {
		return dir
	}
	j, err := journal.Create(filepath.Join(dir, "ng.journal"), 1<<16)
	must(err)
	must(j.Reserve(len(r.journal)))
	for _, rec := range r.journal {
		must(j.Append(rec))
	}
	if !r.unsealed {
		_, err = j.Seal("e1")
		must(err)
	}
	must(j.Close())
	must(os.Truncate(filepath.Join(dir, "ng.journal"), journal.Size))
	return dir
}

func TestPath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*run)
		want   []string // each in the error; none for a run that passes
	}{
		{name: "passes", change: func(*run) {}},
		{name: "no journal", change: func(r *run) { r.journal = nil }, want: []string{"ng.journal"}},
		{name: "unknown block", change: func(r *run) { r.re.Spec.Block = "b9" }, want: []string{`no EndpointOwnership has block "b9" of RelayEpoch re-1`}},
		{name: "fixed inventory", change: func(r *run) { r.eos.Items[0].Spec.Blocks[1].KamailioSetID = 1 }, want: []string{"block b1 has set 1"}},
		{name: "no answer", change: func(r *run) { r.caller = r.callee }, want: []string{"caller sent no INVITE"}},
		{name: "caller's media elsewhere", change: func(r *run) { r.re.Spec.Block = "b1" }, want: []string{"ua-a got audio at 10.89.0.3 port 1100, not in block b1", "ua-b got audio"}},
		{name: "another relay's journal", change: func(r *run) { r.journal[0].CallID, r.journal[1].CallID = "c2", "c2" }, want: []string{"the journal has no request of call c1"}},
		{name: "another epoch's seal", change: func(r *run) { r.re.Spec.Epoch = "e2" }, want: []string{"does not end with the seal of epoch e2"}},
		{name: "one side deaf", change: func(r *run) { r.heard["ua-b"] = "" }, want: []string{"ua-b does not hear ua-a"}},
		{name: "call cut short", change: func(r *run) { r.recorded = 2 * time.Second }, want: []string{"ua-a does not hear ua-b: recorded 2s of a 20s call"}},
		{name: "unplanned end", change: func(r *run) { r.re.Status.Node.EndReason = "UnplannedEnd" }, want: []string{`for "UnplannedEnd"`}},
		{name: "quarantined", change: func(r *run) {
			r.bqs.Items = []v1alpha1.BlockQuarantine{{ObjectMeta: metav1.ObjectMeta{Name: "q1"}, Spec: v1alpha1.BlockQuarantineSpec{Block: "b0", Reason: "ForcedStop"}}}
		}, want: []string{"BlockQuarantine q1 names block b0 for ForcedStop"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := passing()
			tc.change(&r)
			err := errors.Join(Path(r.write(t)))
			if len(tc.want) == 0 && err != nil {
				t.Fatalf("Path() = %v, want nil", err)
			}
			for _, w := range tc.want {
				if err == nil || !strings.Contains(err.Error(), w) {
					t.Errorf("Path() = %v, want %q in it", err, w)
				}
			}
		})
	}
}

// A run of the demo, with the fixed inventory's one block a worker, passes
// only without drawn, and its other checks stay.
func TestDemo(t *testing.T) {
	r := passing()
	r.eos.Items[0].Spec.Blocks = r.eos.Items[0].Spec.Blocks[:1]
	r.eos.Items[0].Spec.Blocks[0].KamailioSetID = 1
	dir := r.write(t)
	if err := errors.Join(Path(dir)); err == nil || !strings.Contains(err.Error(), "has 1 blocks") {
		t.Errorf("Path() = %v, want one block to fail", err)
	}
	if err := errors.Join(Demo(dir)); err != nil {
		t.Errorf("Demo() = %v, want nil", err)
	}
	r.heard["ua-b"], r.re.Status.Node.EndReason = "", "UnplannedEnd"
	r.journal[0].CallID, r.journal[1].CallID = "c2", "c2"
	r.eos.Items[0].Spec.Blocks[0].MediaFirst = 1200
	err := errors.Join(Demo(r.write(t)))
	for _, want := range []string{"ua-a got audio at 10.89.0.3 port 1100, not in block b0", "ua-b got audio at 10.89.0.3 port 1102, not in block b0",
		"ua-b does not hear ua-a", `for "UnplannedEnd"`, "no request of call c1"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Demo() = %v, want %q in it", err, want)
		}
	}
}

// A forked call that ua-d answered, while ua-b only rang, passes on ua-d.
func TestAnswered(t *testing.T) {
	r := passing()
	r.heard = map[string]string{"ua-a": "ua-d", "ua-d": "ua-a"}
	dir := r.write(t)
	// Only ua-d's log has the call.
	for ua, log := range map[string]string{"ua-b": "", "ua-d": r.callee} {
		if err := os.WriteFile(filepath.Join(dir, "call", ua, "out/pjsua.log"), []byte(log), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(Answered(dir, "ua-d")); err != nil {
		t.Errorf("Answered(ua-d) = %v, want nil", err)
	}
	if err := errors.Join(Path(dir)); err == nil || !strings.Contains(err.Error(), "ua-a does not hear ua-b") {
		t.Errorf("Path() = %v, want ua-a not to hear ua-b", err)
	}
}

// AnsweredJudgments read ua-d's log and want the relay to confirm ua-d's
// address, where Judgments want ua-b's.
func TestAnsweredJudgments(t *testing.T) {
	r, tp := lab5a(t)
	r.relayLogs["relay-1"] = strings.ReplaceAll(r.relayLogs["relay-1"], "10.77.0.22:", "10.77.0.24:")
	dir, call := writeFormal(t, r, tp, true)
	if err := os.Rename(filepath.Join(call, "ua-b"), filepath.Join(call, "ua-d")); err != nil {
		t.Fatal(err)
	}
	js, _, err := AnsweredJudgments(dir, call, "ua-d", time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[runjson.ID]string{}
	for _, j := range js {
		got[j.ID] = fmt.Sprintf("%s %v", j.Result, j.Evidence)
	}
	for id, want := range map[runjson.ID]string{
		"path-in-block-ua-a": "holds [g2-endpointownerships g2-relayepoch ua-a-log]",
		"path-in-block-ua-d": "holds [g2-endpointownerships g2-relayepoch ua-d-log]",
		"path-in-block-ua-b": "",
		"path-relay-log":     "holds [bridge-pcap g2-relay-2-log g2-relay-1-log]",
	} {
		if got[id] != want {
			t.Errorf("%s: %q, want %q", id, got[id], want)
		}
	}
	if !strings.HasSuffix(got["path-offered"], "[g2-relayepoch g2-ng-journal ua-a-log ua-d-log]") {
		t.Errorf("path-offered: %q, want ua-d's log in its evidence", got["path-offered"])
	}
}

// A run that blocked the caller's media passes only without heard, and its
// other checks stay.
func TestBlocked(t *testing.T) {
	r := passing()
	r.heard["ua-b"] = ""
	dir := r.write(t)
	if err := errors.Join(Path(dir)); err == nil || !strings.Contains(err.Error(), "ua-b does not hear ua-a") {
		t.Errorf("Path() = %v, want ua-b not to hear ua-a", err)
	}
	if err := errors.Join(Blocked(dir)); err != nil {
		t.Errorf("Blocked() = %v, want nil", err)
	}
	r.journal[0].CallID, r.journal[1].CallID = "c2", "c2"
	if err := errors.Join(Blocked(r.write(t))); err == nil || !strings.Contains(err.Error(), "no request of call c1") {
		t.Errorf("Blocked() of a relay without the call = %v, want no request of c1", err)
	}
	if fail, void := Blocked(t.TempDir()); fail != nil || void == nil || !strings.Contains(void.Error(), "relayepoch.json") {
		t.Errorf("Blocked() of an empty directory = %v, %v, want the missing files in void alone", fail, void)
	}
}

// Each check of a failing run names only its own failure.
func TestChecks(t *testing.T) {
	r := passing()
	r.journal[0].CallID, r.journal[1].CallID = "c2", "c2"
	r.heard["ua-b"] = ""
	var names, failed []string
	for _, c := range Checks(r.write(t)) {
		names = append(names, c.Name)
		if c.Err != nil {
			failed = append(failed, c.Name)
		}
	}
	if want := []string{"drawn", "in-block-ua-a", "in-block-ua-b", "offered", "heard", "drained"}; !slices.Equal(names, want) {
		t.Errorf("checks %q, want %q", names, want)
	}
	if want := []string{"offered", "heard"}; !slices.Equal(failed, want) {
		t.Errorf("failed %q, want %q", failed, want)
	}
}

// A formal run takes each check but heard as a judgment of kind path, with
// the files it reads copied beside the call.
func TestJudgments(t *testing.T) {
	r := passing()
	r.journal[0].CallID, r.journal[1].CallID = "c2", "c2"
	dir := r.write(t)
	// relay-1 drained; g2path.sh kept relay-2's journal and Kamailio's Pod.
	for name, b := range map[string]string{"ng-relay-2.journal": "j2" + strings.Repeat("\x00", 1<<20) + "x", "kamailio-pod-at-call.json": "{}"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	call := filepath.Join(dir, "call")
	// An earlier judgment's copy leaves nothing in the holes.
	if err := os.Mkdir(filepath.Join(call, "g2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(call, "g2/ng-relay-2.journal"), bytes.Repeat([]byte("y"), 1<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	from, to := time.Date(2026, 12, 17, 1, 0, 0, 0, time.UTC), time.Date(2026, 12, 17, 1, 1, 0, 0, time.UTC)
	js, files, err := Judgments(dir, call, from, to)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, j := range js {
		got = append(got, fmt.Sprintf("%s %s %s %d", j.ID, j.Kind, j.Result, len(j.Evidence)))
		if j.Result == "fail" && (len(j.Reasons) != 1 || !strings.HasPrefix(string(j.Reasons[0]), "content/path-offered: the journal has no request of call c1")) {
			t.Errorf("%s reasons %q", j.ID, j.Reasons)
		}
	}
	want := []string{"path-drawn path holds 1", "path-in-block-ua-a path holds 3", "path-in-block-ua-b path holds 3",
		"path-offered path fail 4", "path-drained path holds 4", "path-offered-keys path void 2", "path-relay-log path void 1", "path-kamailio-guards path void 0", "path-cfg-reads path void 0", "path-control-objects path void 2", "path-evidence path void 1"}
	if !slices.Equal(got, want) {
		t.Errorf("judgments\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(call, string(f.Path)))
		if err != nil || int64(len(b)) != f.Bytes || runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256(b))) != f.SHA256 {
			t.Errorf("file %s at %s: %d bytes, %v; want %d with its SHA-256", f.ID, f.Path, len(b), err, f.Bytes)
		}
	}
	var kept []string
	for _, f := range files[min(4, len(files)):] {
		kept = append(kept, fmt.Sprintf("%s %s %s", f.ID, f.Kind, f.Path))
	}
	if want := []string{"g2-kamailio-pod api-snapshot g2/kamailio-pod-at-call.json", "g2-node-events component-log g2/node-w1-events.jsonl",
		"g2-node-log component-log g2/node-w1.log", "g2-relay-2-ng-journal state-db g2/ng-relay-2.journal"}; len(files) != 8 || !slices.Equal(kept, want) {
		t.Errorf("%d files, the last %q; want 8, the last %q", len(files), kept, want)
	}
	// A journal's zeros stay holes beside the call.
	if n := diskSpace(t, filepath.Join(call, "g2/ng-relay-2.journal")); n >= 1<<20 {
		t.Errorf("g2/ng-relay-2.journal takes %d bytes, want its zeros as holes", n)
	}
	// Two fixed blocks make a reason of two lines, which run.json takes as one.
	r = passing()
	r.eos.Items[0].Spec.Blocks[0].KamailioSetID, r.eos.Items[0].Spec.Blocks[1].KamailioSetID = 1, 1
	dir = r.write(t)
	js, _, err = Judgments(dir, filepath.Join(dir, "call"), from, to)
	if err != nil || len(js) == 0 || len(js[0].Reasons) != 1 || strings.Contains(string(js[0].Reasons[0]), "\n") ||
		!strings.Contains(string(js[0].Reasons[0]), "fixed value?") {
		t.Errorf("drawn of two fixed blocks: %+v, %v; want one line", js, err)
	}
}

func TestWriteSparseFull(t *testing.T) {
	if _, err := writeSparse("/dev/full", strings.NewReader("x")); !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("writeSparse on a full device: %v, want ENOSPC", err)
	}
}

func TestWriteSparseReadError(t *testing.T) {
	want := errors.New("read failed")
	in := io.MultiReader(strings.NewReader("a"), iotest.ErrReader(want))
	if _, err := writeSparse(filepath.Join(t.TempDir(), "f"), in); !errors.Is(err, want) {
		t.Errorf("writeSparse of a source that fails partway: %v, want %v", err, want)
	}
}

// path-evidence holds when the path run has each file that the rules for
// every lab case in docs/cases/g2.md ask for, and voids, naming each,
// when files are missing or unfit.
func TestJudgmentsEvidence(t *testing.T) {
	t.Parallel()
	// write lays out r with each of rulesFiles and the SHA-256 of each
	// state.db; the relay's node is w1 unless node names a worker.
	write := func(node string) string {
		r := passing()
		if node != "" {
			r.re.Spec.Node = node
		}
		dir := r.write(t)
		events, err := os.ReadFile(filepath.Join(dir, "summary/node-w1-events.jsonl"))
		if err == nil {
			err = os.Mkdir(filepath.Join(dir, "previous"), 0o755)
		}
		for _, p := range rulesFiles()[1:] { // r has the journal
			b := []byte(p.id)
			if p.path == "summary/node-"+node+"-events.jsonl" {
				b = events
			}
			if err == nil {
				err = os.WriteFile(filepath.Join(dir, p.path), b, 0o644)
			}
			if err == nil && p.kind == "state-db" {
				err = os.WriteFile(filepath.Join(dir, p.path+".sha256"), fmt.Appendf(nil, "%x\n", sha256.Sum256(b)), 0o644)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}
	judge := func(dir string) (runjson.Judgment, []runjson.File) {
		t.Helper()
		js, files, err := Judgments(dir, filepath.Join(dir, "call"), time.Time{}, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		return js[len(js)-1], files
	}
	dir := write("")
	want := []runjson.ID{"g2-ng-journal", "g2-executor-log", "g2-executor-events", "g2-restarts", "g2-relay-1-end-log", "g2-relay-2-end-log",
		"g2-node-worker-a-events", "g2-worker-a-state", "g2-node-worker-b-events", "g2-worker-b-state"}
	j, files := judge(dir)
	var kinds []string
	for _, f := range files[len(files)-len(want)+1:] {
		kinds = append(kinds, fmt.Sprintf("%s %s", f.ID, f.Kind))
	}
	wantKinds := []string{"g2-executor-log component-log", "g2-executor-events component-log", "g2-restarts component-log", "g2-relay-1-end-log component-log",
		"g2-relay-2-end-log component-log", "g2-node-worker-a-events component-log", "g2-worker-a-state state-db",
		"g2-node-worker-b-events component-log", "g2-worker-b-state state-db"}
	if j.ID != "path-evidence" || j.Result != "holds" || !slices.Equal(j.Evidence, want) || len(files) != 5+len(want) || !slices.Equal(kinds, wantKinds) {
		t.Errorf("%s %s on %v, files %q; want path-evidence holding on %v, files %q", j.ID, j.Result, j.Evidence, kinds, want, wantKinds)
	}
	// fault judges a copy of dir after change; the judgment rests on the
	// files left.
	fault := func(change func(d string) error) runjson.Judgment {
		t.Helper()
		d := t.TempDir()
		err := os.CopyFS(d, os.DirFS(dir))
		if err == nil {
			err = change(d)
		}
		if err != nil {
			t.Fatal(err)
		}
		j, _ := judge(d)
		return j
	}
	remove := func(names ...string) func(string) error {
		return func(d string) error {
			for _, n := range names {
				if err := os.Remove(filepath.Join(d, n)); err != nil {
					return err
				}
			}
			return nil
		}
	}
	put := func(name, b string) func(string) error {
		return func(d string) error { return os.WriteFile(filepath.Join(d, name), []byte(b), 0o644) }
	}
	for _, p := range rulesFiles() {
		j := fault(remove(p.path))
		if j.Result != "void" || len(j.Reasons) != 1 || string(j.Reasons[0]) != "observation-requirement/path-evidence: no "+p.path || len(j.Evidence) != len(want)-1 {
			t.Errorf("without %s: %s on %v, %q; want void naming it, on the other files", p.path, j.Result, j.Evidence, j.Reasons)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(string) error
		want   string // the reason after observation-requirement/path-evidence: ; "" for holds
	}{
		{"two files missing", remove("summary/kamailio-executor.log", "state-worker-b.db"), "no summary/kamailio-executor.log; no state-worker-b.db"},
		{"an empty journal", put("ng.journal", ""), "ng.journal is empty"},
		{"an empty state.db", put("state-worker-a.db", ""), "state-worker-a.db is empty"},
		{"an empty end log", put("summary/relay-relay-1-end.log", ""), "summary/relay-relay-1-end.log is empty"},
		{"no SHA-256 of a state.db", remove("state-worker-b.db.sha256"), "no state-worker-b.db.sha256"},
		{"a state.db changed after the copy", put("state-worker-a.db.sha256", fmt.Sprintf("%x\n", sha256.Sum256([]byte("other")))),
			"state-worker-a.db differs from its .sha256"},
		{"the executor restarted", put("previous/restarts.txt", "kamailio/kamailio-0 executor restarted 1 times: kamailio-kamailio-0-executor-1.log\n"),
			"kamailio/kamailio-0 executor restarted 1 times"},
		{"another namespace's container restarted", put("previous/restarts.txt", "dra-voip-system/kamailio/x node restarted 2 times: no log\n"), ""},
		{"empty executor events", put("summary/kamailio-executor-events.jsonl", ""), ""},
	} {
		j := fault(tc.change)
		got := string(j.Result)
		if len(j.Reasons) > 0 {
			got = strings.TrimPrefix(string(j.Reasons[0]), "observation-requirement/path-evidence: ")
		}
		if tc.want == "" && got != "holds" || tc.want != "" && (j.Result != "void" || got != tc.want) {
			t.Errorf("%s: %s, %q; want %q", tc.name, j.Result, got, tc.want)
		}
	}
	// The relay's worker's events are filed once, as the checks read them.
	onA := write("worker-a")
	j, files = judge(onA)
	paths := map[runjson.RelPath]bool{}
	for _, f := range files {
		if paths[f.Path] {
			t.Errorf("%s filed twice", f.Path)
		}
		paths[f.Path] = true
	}
	if j.Result != "holds" || !slices.Contains(j.Evidence, "g2-node-events") || slices.Contains(j.Evidence, "g2-node-worker-a-events") {
		t.Errorf("relay on worker-a: %s on %v; want holds on g2-node-events", j.Result, j.Evidence)
	}
	// A cut log of either worker voids it, also one whose events are filed.
	for _, tc := range []struct {
		worker string
		judge  func(dir, call string, from, to time.Time) ([]runjson.Judgment, []runjson.File, error)
	}{{"worker-b", Judgments}, {"worker-a", StoppedJudgments}} {
		dir := write("worker-a")
		if err := put("summary/node-"+tc.worker+".log.cut", "")(dir); err != nil {
			t.Fatal(err)
		}
		js, _, err := tc.judge(dir, filepath.Join(dir, "call"), time.Time{}, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		want := "observation-requirement/path-evidence: summary/node-" + tc.worker + ".log was not read to its end"
		if j := js[len(js)-1]; j.ID != "path-evidence" || j.Result != "void" || len(j.Reasons) != 1 || string(j.Reasons[0]) != want {
			t.Errorf("%s's log cut: %s %s %q; want path-evidence void, %q", tc.worker, j.ID, j.Result, j.Reasons, want)
		}
	}
	// Events may be empty, also those that a check has filed.
	if err := put("summary/node-worker-a-events.jsonl", "")(onA); err != nil {
		t.Fatal(err)
	}
	if j, _ = judge(onA); j.Result != "holds" {
		t.Errorf("relay on worker-a without events: %s, %q; want holds", j.Result, j.Reasons)
	}
}

// stopped is passing as M20's stop-relay leaves it: the relay ended
// unplanned, its block quarantined, and no UA heard the other after the
// stop.
func stopped() run {
	r := passing()
	r.re.Status.Node.EndReason = "UnplannedEnd"
	r.bqs.Items = []v1alpha1.BlockQuarantine{{ObjectMeta: metav1.ObjectMeta{Name: "q1"},
		Spec: v1alpha1.BlockQuarantineSpec{Node: "w1", Block: "b0", Reason: "UnplannedEnd"}}}
	r.record = r.record[:1]
	r.heard = map[string]string{}
	r.unsealed = true
	return r
}

func TestStopped(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*run)
		want   string // in the error; "" for a run that passes
	}{
		{name: "passes", change: func(*run) {}},
		{name: "planned end", change: func(r *run) { r.re.Status.Node.EndReason = "PlannedEnd" }, want: `for "PlannedEnd", want Ended for UnplannedEnd`},
		{name: "no quarantine", change: func(r *run) { r.bqs.Items = nil }, want: "no BlockQuarantine holds block b0 of node w1"},
		{name: "another block's quarantine", change: func(r *run) { r.bqs.Items[0].Spec.Block = "b1" }, want: "no BlockQuarantine holds block b0"},
		{name: "another node's quarantine", change: func(r *run) { r.bqs.Items[0].Spec.Node = "w2" }, want: "no BlockQuarantine holds block b0"},
		{name: "another reason", change: func(r *run) { r.bqs.Items[0].Spec.Reason = "ForcedStop" }, want: "no BlockQuarantine holds block b0"},
		{name: "no offer", change: func(r *run) { r.journal[0].CallID, r.journal[1].CallID = "c2", "c2" }, want: "the journal has no request of call c1"},
		{name: "media elsewhere", change: func(r *run) { r.re.Spec.Block = "b1"; r.bqs.Items[0].Spec.Block = "b1" }, want: "not in block b1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := stopped()
			tc.change(&r)
			err, _ := Stopped(r.write(t))
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Stopped() = %v, want %q", err, tc.want)
			}
		})
	}
	// Path fails the same run: it did not drain and no UA heard the other.
	if err, _ := Path(stopped().write(t)); err == nil || !strings.Contains(err.Error(), "does not hear") || !strings.Contains(err.Error(), "UnplannedEnd") {
		t.Errorf("Path() of a stopped run = %v", err)
	}
	var names []string
	for _, c := range StoppedChecks(stopped().write(t)) {
		names = append(names, c.Name)
	}
	if want := []string{"drawn", "in-block-ua-a", "in-block-ua-b", "offered", "quarantined"}; !slices.Equal(names, want) {
		t.Errorf("checks %q, want %q", names, want)
	}
}

// A UA's log that does not show the call voids the judgments that read it,
// and hides no fault that the other log shows.
func TestJudgmentsUnseen(t *testing.T) {
	t.Parallel()
	invite, torn := "INVITE sip:ua-b@10.89.0.222 SIP/2.0", "12:00:09.000 "
	outside := func(r *run) {
		r.caller = logged("TX", invite, "c1", "2 INVITE", "10.89.0.221", 4000) + logged("RX", "SIP/2.0 200 OK", "c1", "2 INVITE", "10.89.0.9", 1100)
	}
	for _, tc := range []struct {
		name   string
		change func(*run)
		want   string // of path-in-block-ua-a, path-in-block-ua-b and path-offered
	}{
		{"ua-a's log empty", func(r *run) { r.caller = "" }, "void holds holds"},
		{"ua-b's log empty", func(r *run) { r.callee = "" }, "holds void holds"},
		{"both empty", func(r *run) { r.caller, r.callee = "", "" }, "void void void"},
		{"no 200 in ua-a's log", func(r *run) { r.caller = logged("TX", invite, "c1", "2 INVITE", "10.89.0.221", 4000) }, "void holds holds"},
		{"a broken SDP in ua-a's 200", func(r *run) {
			r.caller = logged("TX", invite, "c1", "2 INVITE", "10.89.0.221", 4000) + logged("RX", "SIP/2.0 200 OK", "c1", "2 INVITE", "none", 1100)
		}, "fail holds holds"},
		{"a broken SDP in ua-b's INVITE", func(r *run) { r.callee = logged("RX", invite, "c1", "5 INVITE", "none", 1102) }, "holds fail holds"},
		{"two calls in ua-b's log, ua-a's empty", func(r *run) {
			r.caller, r.callee = "", r.callee+logged("RX", invite, "c2", "5 INVITE", "10.89.0.3", 1102)
		}, "void void void"},
		{"ua-a's log cut inside a prefix", func(r *run) { r.caller += torn }, "void holds holds"},
		{"ua-b's log cut inside a prefix", func(r *run) { r.callee += torn }, "holds void holds"},
		{"ua-a's log cut inside a prefix, ua-b's empty", func(r *run) { r.caller, r.callee = r.caller+torn, "" }, "void void holds"},
		{"ua-a's log empty, ua-b's cut inside a prefix", func(r *run) { r.caller, r.callee = "", r.callee+torn }, "void void void"},
		{"ua-a outside the block, its log cut inside a prefix", func(r *run) { outside(r); r.caller += torn }, "fail holds holds"},
		{"ua-b outside the block, its log cut inside a prefix", func(r *run) { r.callee = logged("RX", invite, "c1", "5 INVITE", "10.89.0.9", 1102) + torn }, "holds fail holds"},
		{"no audio in ua-a's 200, its log cut inside a prefix", func(r *run) { r.caller = strings.ReplaceAll(r.caller, "m=audio", "m=video") + torn }, "fail holds holds"},
		{"no body in ua-a's 200, its log cut inside a prefix", func(r *run) {
			r.caller = logged("TX", invite, "c1", "2 INVITE", "10.89.0.221", 4000) + logged("RX", "SIP/2.0 200 OK", "c1", "2 INVITE", "", 0) + torn
		}, "fail holds holds"},
		{"no body in ua-b's INVITE, its log cut inside a prefix", func(r *run) { r.callee = logged("RX", invite, "c1", "5 INVITE", "", 0) + torn }, "holds fail holds"},
		{"a broken SDP in ua-b's INVITE, its log cut inside a prefix", func(r *run) { r.callee = logged("RX", invite, "c1", "5 INVITE", "none", 1102) + torn }, "holds fail holds"},
		{"ua-a outside the block, ua-b's log empty", func(r *run) { outside(r); r.callee = "" }, "fail void holds"},
		{"ua-b outside the block, ua-a's log empty", func(r *run) { r.caller, r.callee = "", logged("RX", invite, "c1", "5 INVITE", "10.89.0.9", 1102) }, "void fail holds"},
		{"no request in the journal, ua-b's log empty", func(r *run) { r.journal[0].CallID, r.journal[1].CallID, r.callee = "c2", "c2", "" }, "holds void fail"},
	} {
		r := passing()
		tc.change(&r)
		dir := r.write(t)
		js, _, err := Judgments(dir, filepath.Join(dir, "call"), time.Time{}, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, id := range []runjson.ID{"path-in-block-ua-a", "path-in-block-ua-b", "path-offered"} {
			i := slices.IndexFunc(js, func(j runjson.Judgment) bool { return j.ID == id })
			got = append(got, string(js[i].Result))
			if c := map[runjson.JudgmentResult]string{"void": "observation-requirement/", "fail": "content/"}[js[i].Result]; c != "" && !strings.HasPrefix(string(js[i].Reasons[0]), c+string(id)) {
				t.Errorf("%s: %s is %s for %q, want %s", tc.name, id, js[i].Result, js[i].Reasons, c)
			}
		}
		if s := strings.Join(got, " "); s != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, s, tc.want)
		}
	}
}

// A node's log that is not whole voids path-drained alone, and hides no
// fault that the rest of the run shows.
func TestJudgmentsNodeLog(t *testing.T) {
	t.Parallel()
	const log, record = "summary/node-w1.log", "summary/node-w1-events.jsonl"
	edit := func(f func([]byte) []byte, names ...string) func(string) error {
		return func(dir string) error {
			for _, name := range names {
				b, err := os.ReadFile(filepath.Join(dir, name))
				if err == nil {
					err = os.WriteFile(filepath.Join(dir, name), f(b), 0o644)
				}
				if err != nil {
					return err
				}
			}
			return nil
		}
	}
	without := func(line int) func([]byte) []byte {
		return func(b []byte) []byte {
			return bytes.Join(slices.Delete(bytes.SplitAfter(b, []byte("\n")), line, line+1), nil)
		}
	}
	broken := func(b []byte) []byte { return append(b, "{\n"...) }
	whole := func(string) error { return nil }
	cut := edit(func(b []byte) []byte { return b[:len(b)-1] }, log)
	quarantined := func(r *run) {
		r.bqs.Items = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Node: "w1", Block: "b0", Reason: "CleaningDeadline"}}}
	}
	for _, tc := range []struct {
		name string
		lose func(dir string) error
		run  func(*run)
		want runjson.JudgmentResult
	}{
		{"empty", edit(func([]byte) []byte { return nil }, log, record), nil, "void"},
		{"without the epoch-ready", edit(without(0), log, record), nil, "void"},
		{"cut", cut, nil, "void"},
		{"with an error of kubelet", edit(func(b []byte) []byte { return append(b, "unable to retrieve container logs for x\n"...) }, log), nil, "void"},
		{"no log", func(dir string) error { return os.Remove(filepath.Join(dir, log)) }, nil, "void"},
		{"no events", func(dir string) error { return os.Remove(filepath.Join(dir, record)) }, nil, "void"},
		{"cut, still cooling", cut, func(r *run) { r.record = r.record[:4] }, "void"},
		{"cut, a move lost", cut, func(r *run) { r.record = slices.Delete(r.record, 3, 4) }, "void"},
		{"cut, retired", cut, func(r *run) { r.record[4] = moved("b0", "Cooling", "Retired") }, "fail"},
		{"empty, quarantined", edit(func([]byte) []byte { return nil }, log, record), quarantined, "fail"},
		{"without the epoch-ready, quarantined", edit(without(0), log, record), quarantined, "fail"},
		{"cut, quarantined", cut, quarantined, "fail"},
		{"empty, unplanned end", edit(func([]byte) []byte { return nil }, log, record), func(r *run) { r.re.Status.Node.EndReason = "UnplannedEnd" }, "fail"},
		{"a broken line", edit(broken, record), nil, "void"},
		{"a broken line, retired", edit(broken, record), func(r *run) { r.record[4] = moved("b0", "Cooling", "Retired") }, "fail"},
		{"whole, still cooling", whole, func(r *run) { r.record = r.record[:4] }, "fail"},
		{"whole, never draining", whole, func(r *run) { r.record = r.record[:1] }, "fail"},
	} {
		r := passing()
		if tc.run != nil {
			tc.run(&r)
		}
		dir := r.write(t)
		if err := tc.lose(dir); err != nil {
			t.Fatal(err)
		}
		js, files, err := Judgments(dir, filepath.Join(dir, "call"), time.Time{}, time.Time{})
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		for _, j := range js {
			want := runjson.JudgmentResult("holds")
			switch j.ID {
			case "path-drained":
				want = tc.want
			case "path-drawn", "path-in-block-ua-a", "path-in-block-ua-b", "path-offered":
			default:
				continue // reads what passing has none of
			}
			if j.Result != want {
				t.Errorf("%s: %s %s for %q, want %s", tc.name, j.ID, j.Result, j.Reasons, want)
			}
			why := fmt.Sprint(j.Reasons)
			if missing := strings.HasPrefix(tc.name, "no "); j.ID == "path-drained" && missing != strings.Contains(why, "no such file") || strings.Contains(why, dir) {
				t.Errorf("%s: %s is %s for %s", tc.name, j.ID, j.Result, why)
			}
			for _, id := range j.Evidence {
				if strings.HasPrefix(string(id), "g2-") && !slices.ContainsFunc(files, func(f runjson.File) bool { return f.ID == id }) {
					t.Errorf("%s: %s rests on %s, which the run lacks", tc.name, j.ID, id)
				}
			}
		}
	}
}

// tear clears the last bytes of the journal at name's last record.
func tear(t *testing.T, name string) {
	t.Helper()
	f, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 1<<20) // its records are in less
	if _, err = io.ReadFull(f, b); err == nil {
		_, err = f.WriteAt(make([]byte, 4), int64(len(bytes.TrimRight(b, "\x00"))-4))
	}
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
}

// A journal copied while its gate writes the last record ends in a torn one.
// path-offered is judged by the records before it, and is void when they do
// not show what it needs. A relay that ended as planned had sealed its
// journal before the copy, so there a torn record is a fault.
func TestJudgmentsTorn(t *testing.T) {
	t.Parallel()
	running := func(r *run) { r.re.Status.Node = v1alpha1.RelayNodeStatus{Phase: "Registrable"} }
	for _, tc := range []struct {
		name   string
		change func(*run)
		judge  func(dir, call string, from, to time.Time) ([]runjson.Judgment, []runjson.File, error)
		want   runjson.JudgmentResult
	}{
		{"the seal", running, Judgments, "void"},
		{"the reply", func(r *run) { running(r); r.unsealed = true }, Judgments, "void"},
		{"the seal of a refused offer", func(r *run) { running(r); r.journal[1].Result = "error" }, Judgments, "fail"},
		{"the seal, stopped", running, StoppedJudgments, "holds"},
		{"the reply, stopped", func(r *run) { running(r); r.unsealed = true }, StoppedJudgments, "void"},
		{"the seal, ended as planned", func(*run) {}, Judgments, "fail"},
		{"the reply, ended as planned", func(r *run) { r.unsealed = true }, Judgments, "fail"},
	} {
		r := passing()
		tc.change(&r)
		dir := r.write(t)
		tear(t, filepath.Join(dir, "ng.journal"))
		js, _, err := tc.judge(dir, filepath.Join(dir, "call"), time.Time{}, time.Time{})
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		i := slices.IndexFunc(js, func(j runjson.Judgment) bool { return j.ID == "path-offered" })
		if js[i].Result != tc.want {
			t.Errorf("%s: path-offered %s for %q, want %s", tc.name, js[i].Result, js[i].Reasons, tc.want)
		}
		if strings.Contains(tc.name, "refused") && (len(js[i].Reasons) != 2 || !strings.HasPrefix(string(js[i].Reasons[1]), "observation-requirement/path-offered: ")) {
			t.Errorf("%s: path-offered fails for %q, want the torn record beside it", tc.name, js[i].Reasons)
		}
	}
}

// StoppedJudgments judge a stopped run by StoppedChecks: its journal has
// no seal and its block is quarantined, which Judgments fail.
func TestStoppedJudgments(t *testing.T) {
	results := func(js []runjson.Judgment, _ []runjson.File, err error) map[string]string {
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]string{}
		for _, j := range js {
			m[string(j.ID)] = fmt.Sprintf("%s %v", j.Result, j.Evidence)
		}
		return m
	}
	dir := stopped().write(t)
	call := filepath.Join(dir, "call")
	got := results(StoppedJudgments(dir, call, time.Time{}, time.Time{}))
	if want := "holds [g2-relayepoch g2-blockquarantines]"; got["path-quarantined"] != want || got["path-drained"] != "" || !strings.HasPrefix(got["path-offered"], "holds") {
		t.Errorf("StoppedJudgments of a stopped run: %v; want path-quarantined %s, path-offered holds, no path-drained", got, want)
	}
	if got := results(Judgments(dir, call, time.Time{}, time.Time{})); !strings.HasPrefix(got["path-drained"], "fail") {
		t.Errorf("Judgments of a stopped run: %v; want path-drained fail", got)
	}
}

// spoil removes file, or leaves nothing, half of its content or no content
// of its kind. A journal ends in zeros, which are no content.
func spoil(t *testing.T, file, how string) {
	t.Helper()
	b, err := os.ReadFile(file)
	switch b = bytes.TrimRight(b, "\x00"); how {
	case "missing":
		err = errors.Join(err, os.Remove(file))
	case "empty":
		err = errors.Join(err, os.WriteFile(file, nil, 0o600))
	case "cut":
		err = errors.Join(err, os.WriteFile(file, b[:len(b)/2], 0o600))
	case "garbled":
		err = errors.Join(err, os.WriteFile(file, []byte("garbled\n"), 0o600))
	}
	if err != nil {
		t.Fatal(err)
	}
}

// results are the names of the checks that fail and of those that are void.
func results(checks []Check) (fail, void []string) {
	for _, c := range checks {
		if c.Err != nil {
			fail = append(fail, c.Name)
		}
		if c.Void != nil {
			void = append(void, c.Name)
		}
	}
	return fail, void
}

const (
	ownerships  = "endpointownerships.json"
	relayEpoch  = "relayepoch.json"
	quarantines = "blockquarantines.json"
	gateJournal = "ng.journal"
	callerLog   = "call/ua-a/out/pjsua.log"
	calleeLog   = "call/ua-b/out/pjsua.log"
)

// A file that cannot be read voids the checks that read it and no other.
func TestChecksUnread(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		file          string
		void, stopped string // of Checks and of StoppedChecks
	}{
		{ownerships, "drawn in-block-ua-a in-block-ua-b", "drawn in-block-ua-a in-block-ua-b"},
		{relayEpoch, "in-block-ua-a in-block-ua-b offered drained", "in-block-ua-a in-block-ua-b quarantined"},
		{quarantines, "drained", "quarantined"},
		{gateJournal, "offered", "offered"},
		{callerLog, "in-block-ua-a", "in-block-ua-a"},
		{calleeLog, "in-block-ua-b", "in-block-ua-b"},
	} {
		for _, how := range []string{"missing", "empty", "cut", "garbled"} {
			dir, stop := passing().write(t), stopped().write(t)
			spoil(t, filepath.Join(dir, tc.file), how)
			spoil(t, filepath.Join(stop, tc.file), how)
			if fail, void := results(Checks(dir)); fail != nil || strings.Join(void, " ") != tc.void {
				t.Errorf("%s %s: fail %q, void %q; want %s void alone", tc.file, how, fail, void, tc.void)
			}
			if fail, void := results(StoppedChecks(stop)); fail != nil || strings.Join(void, " ") != tc.stopped {
				t.Errorf("%s %s, stopped: fail %q, void %q; want %s void alone", tc.file, how, fail, void, tc.stopped)
			}
		}
	}
}

// A RelayEpoch without its epoch, which the seal cannot be compared with,
// voids what one that cannot be read does.
func TestChecksNoEpoch(t *testing.T) {
	for _, tc := range []struct {
		judge func(string) []Check
		run   run
		void  string
	}{
		{Checks, passing(), "in-block-ua-a in-block-ua-b offered drained"},
		{StoppedChecks, stopped(), "in-block-ua-a in-block-ua-b quarantined"},
	} {
		dir := tc.run.write(t)
		for _, epoch := range []string{`{}`, `null`, `{"spec": {"node": "w1", "block": "b0"}, "status": {"node": {"phase": "Ended", "endReason": "PlannedEnd"}}}`} {
			if err := os.WriteFile(filepath.Join(dir, relayEpoch), []byte(epoch), 0o644); err != nil {
				t.Fatal(err)
			}
			if fail, void := results(tc.judge(dir)); fail != nil || strings.Join(void, " ") != tc.void {
				t.Errorf("RelayEpoch %s: fail %q, void %q; want %s void alone", epoch, fail, void, tc.void)
			}
		}
	}
}

// A RelayEpoch without its block or node voids what reads that, and an end
// that it shows wrong still fails.
func TestChecksNoName(t *testing.T) {
	t.Parallel()
	noBlock, noNode := func(r *run) { r.re.Spec.Block = "" }, func(r *run) { r.re.Spec.Node = "" }
	for _, tc := range []struct {
		name       string
		judge      func(string) []Check
		run        run
		lose       func(*run)
		end        string
		fail, void string
	}{
		{"no block", Checks, passing(), noBlock, "PlannedEnd", "", "in-block-ua-a in-block-ua-b drained"},
		{"no block, unplanned end", Checks, passing(), noBlock, "UnplannedEnd", "drained", "in-block-ua-a in-block-ua-b drained"},
		{"no block, no end", Checks, passing(), noBlock, "", "drained", "in-block-ua-a in-block-ua-b drained"},
		{"no node", Checks, passing(), noNode, "PlannedEnd", "", "drained"},
		{"no node, unplanned end", Checks, passing(), noNode, "UnplannedEnd", "drained", "drained"},
		{"no block, stopped", StoppedChecks, stopped(), noBlock, "UnplannedEnd", "", "in-block-ua-a in-block-ua-b quarantined"},
		{"no node, stopped", StoppedChecks, stopped(), noNode, "UnplannedEnd", "", "quarantined"},
		{"no node, stopped, planned end", StoppedChecks, stopped(), noNode, "PlannedEnd", "quarantined", "quarantined"},
	} {
		tc.lose(&tc.run)
		tc.run.re.Status.Node.EndReason = tc.end
		if fail, void := results(tc.judge(tc.run.write(t))); strings.Join(fail, " ") != tc.fail || strings.Join(void, " ") != tc.void {
			t.Errorf("%s: fail %q, void %q; want %q and %q", tc.name, fail, void, tc.fail, tc.void)
		}
	}
}

// What a RelayEpoch without its epoch shows wrong fails the drain, with the
// void beside it.
func TestChecksFailNoEpoch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*run)
		want   string
	}{
		{"unplanned end", func(r *run) { r.re.Status.Node.EndReason = "UnplannedEnd" }, `for "UnplannedEnd", want Ended for PlannedEnd`},
		{"quarantined", func(r *run) {
			r.bqs.Items = []v1alpha1.BlockQuarantine{{ObjectMeta: metav1.ObjectMeta{Name: "q1"}, Spec: v1alpha1.BlockQuarantineSpec{Block: "b0", Reason: "ForcedStop"}}}
		}, "BlockQuarantine q1 names block b0 for ForcedStop"},
		{"quarantined, no end", func(r *run) {
			r.re.Status.Node.EndReason = ""
			r.bqs.Items = []v1alpha1.BlockQuarantine{{ObjectMeta: metav1.ObjectMeta{Name: "q1"}, Spec: v1alpha1.BlockQuarantineSpec{Block: "b0", Reason: "ForcedStop"}}}
		}, "BlockQuarantine q1 names block b0 for ForcedStop"},
	} {
		r := passing()
		r.re.Spec.Epoch = ""
		tc.change(&r)
		cs := Checks(r.write(t))
		c := cs[len(cs)-1]
		if c.Name != "drained" || c.Err == nil || !strings.Contains(c.Err.Error(), tc.want) || c.Void == nil || !strings.Contains(c.Void.Error(), "no spec.epoch") {
			t.Errorf("%s: %s fails for %v, void for %v; want drained to fail for %q and the epoch void", tc.name, c.Name, c.Err, c.Void, tc.want)
		}
	}
}

// A list of BlockQuarantines without items is not one that was read.
func TestChecksNoQuarantineItems(t *testing.T) {
	dir, stop := passing().write(t), stopped().write(t)
	for _, list := range []string{`{}`, `null`, `{"items": null}`} {
		for _, d := range []string{dir, stop} {
			if err := os.WriteFile(filepath.Join(d, quarantines), []byte(list), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if fail, void := results(Checks(dir)); fail != nil || !slices.Equal(void, []string{"drained"}) {
			t.Errorf("BlockQuarantines %s: fail %q, void %q; want drained void alone", list, fail, void)
		}
		if fail, void := results(StoppedChecks(stop)); fail != nil || !slices.Equal(void, []string{"quarantined"}) {
			t.Errorf("BlockQuarantines %s, stopped: fail %q, void %q; want quarantined void alone", list, fail, void)
		}
	}
}

// What the files that are left show wrong fails its check, with the void
// beside it.
func TestChecksFailUnread(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*run)
		check  string   // fails
		lost   []string // each in a run of its own
	}{
		{"a fixed block", func(r *run) { r.eos.Items[0].Spec.Blocks[1].KamailioSetID = 1 }, "drawn", []string{relayEpoch, quarantines, gateJournal, callerLog, calleeLog}},
		{"no such block", func(r *run) { r.re.Spec.Block = "b9" }, "in-block-ua-a", []string{gateJournal, callerLog, calleeLog}},
		{"no audio", func(r *run) { r.caller = strings.ReplaceAll(r.caller, "m=audio", "m=video") }, "in-block-ua-a", []string{ownerships, relayEpoch, gateJournal, calleeLog}},
		{"offer refused", func(r *run) { r.journal[1].Result = "error" }, "offered", []string{relayEpoch, callerLog, calleeLog}},
		{"no seal", func(r *run) { r.unsealed = true }, "offered", []string{relayEpoch, callerLog, calleeLog}},
		{"another epoch's seal", func(r *run) { r.re.Spec.Epoch = "e2" }, "offered", []string{callerLog, calleeLog}},
		{"unplanned end", func(r *run) { r.re.Status.Node.EndReason = "UnplannedEnd" }, "drained", []string{ownerships, quarantines, gateJournal, callerLog, calleeLog}},
	} {
		for _, file := range tc.lost {
			r := passing()
			tc.change(&r)
			dir := r.write(t)
			spoil(t, filepath.Join(dir, file), "missing")
			if fail, void := results(Checks(dir)); !slices.Contains(fail, tc.check) || void == nil {
				t.Errorf("%s without %s: fail %q, void %q; want %s to fail and a void", tc.name, file, fail, void, tc.check)
			}
		}
	}
	r := stopped()
	r.bqs.Items = nil
	dir := r.write(t)
	spoil(t, filepath.Join(dir, gateJournal), "missing")
	if fail, void := results(StoppedChecks(dir)); !slices.Equal(fail, []string{"quarantined"}) || !slices.Equal(void, []string{"offered"}) {
		t.Errorf("stopped, no quarantine and no journal: fail %q, void %q; want quarantined and offered", fail, void)
	}
	// The planned end of a relay that was to be stopped needs no quarantines.
	r = stopped()
	r.re.Status.Node.EndReason = "PlannedEnd"
	dir = r.write(t)
	spoil(t, filepath.Join(dir, quarantines), "missing")
	if fail, void := results(StoppedChecks(dir)); !slices.Equal(fail, []string{"quarantined"}) || !slices.Equal(void, []string{"quarantined"}) {
		t.Errorf("planned end and no quarantines read: fail %q, void %q; want quarantined in both", fail, void)
	}
	// Without the UAs' logs nothing names the call, but the seal is missing.
	r = passing()
	r.unsealed = true
	dir = r.write(t)
	spoil(t, filepath.Join(dir, callerLog), "missing")
	spoil(t, filepath.Join(dir, calleeLog), "missing")
	if fail, void := results(Checks(dir)); !slices.Equal(fail, []string{"offered"}) || !slices.Contains(void, "offered") {
		t.Errorf("no seal and no UA log: fail %q, void %q; want offered in both", fail, void)
	}
}

// A formal run that lacks a file is judged on the others, and no judgment
// rests on the file.
func TestJudgmentsLost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		file, void string
		lost       runjson.ID
	}{
		{ownerships, "path-drawn path-in-block-ua-a path-in-block-ua-b", "g2-endpointownerships"},
		{relayEpoch, "path-in-block-ua-a path-in-block-ua-b path-offered path-drained", "g2-relayepoch"},
		{quarantines, "path-drained", "g2-blockquarantines"},
		{gateJournal, "path-offered", "g2-ng-journal"},
		{callerLog, "path-in-block-ua-a", "ua-a-log"},
		{calleeLog, "path-in-block-ua-b", "ua-b-log"},
	} {
		dir := passing().write(t)
		spoil(t, filepath.Join(dir, tc.file), "missing")
		js, files, err := Judgments(dir, filepath.Join(dir, "call"), time.Time{}, time.Time{})
		if err != nil {
			t.Errorf("without %s: %v", tc.file, err)
			continue
		}
		var void []string
		for _, j := range js {
			if slices.Contains(j.Evidence, tc.lost) || strings.Contains(fmt.Sprint(j.Reasons), dir) {
				t.Errorf("without %s: %s rests on %q for %q", tc.file, j.ID, j.Evidence, j.Reasons)
			}
			if j.ID == "path-offered-keys" {
				break // it and those after it read files that passing has none of
			}
			if j.Result != "holds" {
				void = append(void, strings.TrimPrefix(string(j.Result)+" ", "void ")+string(j.ID))
			}
		}
		if got := strings.Join(void, " "); got != tc.void || slices.ContainsFunc(files, func(f runjson.File) bool { return f.ID == tc.lost }) {
			t.Errorf("without %s: %s void on files %v, want %s", tc.file, got, files, tc.void)
		}
	}
	// The seal and the keys of an offer cannot be compared without the epoch.
	r, tp := lab5a(t)
	dir, call := writeFormal(t, r, tp, true)
	for _, epoch := range []string{`{"spec": {"node": "w1", "block": "b0"}}`, ""} {
		if err := os.WriteFile(filepath.Join(dir, relayEpoch), []byte(epoch), 0o644); err != nil {
			t.Fatal(err)
		}
		js, _, err := Judgments(dir, call, time.Time{}, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range []runjson.ID{"path-offered", "path-offered-keys"} {
			j := js[slices.IndexFunc(js, func(j runjson.Judgment) bool { return j.ID == id })]
			if j.Result != "void" || len(j.Reasons) != 1 || !strings.Contains(string(j.Reasons[0]), relayEpoch) {
				t.Errorf("RelayEpoch %q: %s %s for %q, want void for the file", epoch, id, j.Result, j.Reasons)
			}
		}
	}
}

// One UA's log names the call to pathCallID.
func TestPathCallID(t *testing.T) {
	for _, file := range []string{callerLog, calleeLog} {
		dir := passing().write(t)
		spoil(t, filepath.Join(dir, file), "missing")
		if got := pathCallID(dir, PathCall); got != "c1" {
			t.Errorf("without %s: %q, want c1", file, got)
		}
	}
}

// A copy of the journal that was cut after its seal voids offered, which
// still fails for what its records show.
func TestPathCutJournal(t *testing.T) {
	for _, tc := range []struct {
		change func(*run)
		fail   []string
	}{
		{func(*run) {}, nil},
		{func(r *run) { r.journal[1].Result = "error" }, []string{"offered"}},
		{func(r *run) { r.journal[0].CallID, r.journal[1].CallID = "c2", "c2" }, []string{"offered"}},
	} {
		r := passing()
		tc.change(&r)
		dir := r.write(t)
		if err := os.Truncate(filepath.Join(dir, gateJournal), 1<<16); err != nil {
			t.Fatal(err)
		}
		if fail, void := results(Checks(dir)); !slices.Equal(fail, tc.fail) || !slices.Equal(void, []string{"offered"}) {
			t.Errorf("journal %+v: fail %q, void %q; want %q and offered", r.journal, fail, void, tc.fail)
		}
		if fail, void := Path(dir); (fail != nil) != (tc.fail != nil) || void == nil || !strings.Contains(void.Error(), "ng.journal has 65536 of ") {
			t.Errorf("Path() = %v, %v, want the cut journal in void", fail, void)
		}
	}
}
