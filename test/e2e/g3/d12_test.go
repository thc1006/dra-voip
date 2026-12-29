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
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

func result(t *testing.T, claim, cdi, msg string) events.Event {
	t.Helper()
	b, err := json.Marshal(map[string]string{"claim": claim, "cdiID": cdi, "error": msg})
	if err != nil {
		t.Fatal(err)
	}
	return events.Event{Kind: "prepare-result", Data: b}
}

// refused is relay-x bound to w with claim c, refused once for its
// revoked UID, and a watch that saw it waiting.
func refused(t *testing.T) Refused {
	x := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-x", UID: "p1"}, Spec: corev1.PodSpec{NodeName: "w"}}
	waiting := x
	waiting.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "relay", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{}}}}
	return Refused{
		Pod: x,
		Claim: resourceapi.ResourceClaim{ObjectMeta: metav1.ObjectMeta{Name: "c", UID: "u1"},
			Status: resourceapi.ResourceClaimStatus{Allocation: &resourceapi.AllocationResult{}}},
		Record: []events.Event{{Kind: "unprepare-result", Data: []byte(`{"claim":"u1"}`)},
			result(t, "u1", "", "ClaimRevoked: claim u1 was unprepared")},
		Pods:  []corev1.Pod{waiting},
		Whole: true,
	}
}

type d12Case struct {
	name string
	r    Refused
	want runjson.JudgmentResult
}

func TestD12Precondition(t *testing.T) {
	unbound := refused(t)
	unbound.Pod.Spec.NodeName = ""
	other := refused(t)
	other.Record[1] = result(t, "u1", "", "BlockHeld: b1")
	none := refused(t)
	none.Record = none.Record[:1]
	failed := refused(t)
	failed.Record[0].Data = []byte(`{"claim":"u1","error":"busy"}`)
	another := refused(t)
	another.Record[0].Data = []byte(`{"claim":"u2"}`)
	late := refused(t)
	slices.Reverse(late.Record)
	for _, tt := range []d12Case{
		{name: "revoked after the bind", r: refused(t), want: "holds"},
		{name: "not bound", r: unbound, want: "void"},
		{name: "another refusal first", r: other, want: "void"},
		{name: "no Prepare", r: none, want: "void"},
		{name: "the Unprepare failed", r: failed, want: "void"},
		{name: "only another claim unprepared", r: another, want: "void"},
		{name: "a first Prepare without a revocation", r: late, want: "void"},
		{name: "a CDI ID alone", r: grantedFirst(t), want: "holds"},
		{name: "a CDI ID and another refusal", r: grantedToo(t), want: "holds"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := D12Precondition(tt.r); got.Result != tt.want {
				t.Errorf("D12Precondition() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// grantedFirst has a CDI ID and no refusal.
func grantedFirst(t *testing.T) Refused {
	r := refused(t)
	r.Record[1] = result(t, "u1", "dra.voip/endpoint=claim-u1", "")
	return r
}

// grantedToo has a CDI ID and a refusal for another reason.
func grantedToo(t *testing.T) Refused {
	r := refused(t)
	r.Record = append(r.Record[:1], result(t, "u1", "", "BlockHeld: b1"), result(t, "u1", "dra.voip/endpoint=claim-u1", ""))
	return r
}

func TestD12Verdict(t *testing.T) {
	r := grantedFirst(t)
	for _, tt := range []struct {
		name string
		r    Refused
		want runjson.VerdictValue
	}{
		{name: "a CDI ID alone", r: r, want: "FAIL"},
		{name: "a CDI ID and another refusal", r: grantedToo(t), want: "FAIL"},
		{name: "a CDI ID without a successful Unprepare", r: func() Refused { n := r; n.Record = r.Record[1:]; return n }(), want: "INVALID"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := g1.VariantRun{Observations: append([]g1.Observation{D12Precondition(tt.r), SafeRefusal(tt.r)}, Replaced(tt.r)...)}
			if v.Judge(); v.Verdict.Value != tt.want {
				t.Errorf("verdict %s %q, want %s", v.Verdict.Value, v.Verdict.Reasons, tt.want)
			}
		})
	}
}

func TestSafeRefusal(t *testing.T) {
	granted := refused(t)
	granted.Record = append(granted.Record, result(t, "u1", "dra.voip/block=b1", ""))
	ran := refused(t)
	running := ran.Pods[0]
	running.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "relay", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
	ran.Pods = append(ran.Pods, running)
	otherRan := refused(t)
	y := running
	y.Name, y.UID = "relay-y", "p2"
	otherRan.Pods = append(otherRan.Pods, y)
	cut := refused(t)
	cut.Whole = false
	for _, tt := range []d12Case{
		{name: "refused throughout", r: refused(t), want: "holds"},
		{name: "a later Prepare granted", r: granted, want: "fail"},
		{name: "the container ran", r: ran, want: "fail"},
		{name: "another Pod's container ran", r: otherRan, want: "holds"},
		{name: "watch cut", r: cut, want: "void"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := SafeRefusal(tt.r); got.Result != tt.want {
				t.Errorf("SafeRefusal() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// relayY is a relay Pod of claim, Ready or not.
func relayY(claim string, ready bool) corev1.Pod {
	p := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-y", UID: "p2"}, Status: corev1.PodStatus{
		ResourceClaimStatuses: []corev1.PodResourceClaimStatus{{Name: "endpoint", ResourceClaimName: &claim}}}}
	if ready {
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	}
	return p
}

func TestReplaced(t *testing.T) {
	gone := refused(t).Pods[0]
	gone.DeletionTimestamp = &metav1.Time{Time: time.Unix(1, 0)}
	failed := refused(t).Pods[0]
	failed.Status.Phase = corev1.PodFailed
	replaced := refused(t)
	replaced.Pods = append(replaced.Pods, gone, relayY("relay-y-claim", false), relayY("relay-y-claim", true))
	afterFailure := refused(t)
	afterFailure.Pods = append(afterFailure.Pods, failed, relayY("relay-y-claim", true))
	notReady := refused(t)
	notReady.Pods = append(notReady.Pods, gone, relayY("relay-y-claim", false))
	sameClaim := refused(t)
	sameClaim.Pods = append(sameClaim.Pods, gone, relayY("c", true))
	cut := refused(t)
	cut.Pods = append(cut.Pods, gone, relayY("relay-y-claim", true))
	cut.Whole = false
	tests := []struct {
		name string
		r    Refused
		want [2]runjson.JudgmentResult
	}{
		{name: "stuck", r: refused(t), want: [2]runjson.JudgmentResult{"fail", "fail"}},
		{name: "replaced and Ready", r: replaced, want: [2]runjson.JudgmentResult{"holds", "holds"}},
		{name: "failed, then replaced", r: afterFailure, want: [2]runjson.JudgmentResult{"holds", "holds"}},
		{name: "replaced, not Ready", r: notReady, want: [2]runjson.JudgmentResult{"holds", "fail"}},
		{name: "a Pod of the same claim", r: sameClaim, want: [2]runjson.JudgmentResult{"fail", "fail"}},
		{name: "watch cut", r: cut, want: [2]runjson.JudgmentResult{"void", "void"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for i, o := range Replaced(tt.r) {
				if o.Result != tt.want[i] {
					t.Errorf("%s = %s %q, want %s", o.Kind, o.Result, o.Reasons, tt.want[i])
				}
			}
		})
	}
}

// watchFile writes objects as the events of kubectl get --watch
// --output-watch-events -o json.
func watchFile(t *testing.T, file string, objects ...any) {
	t.Helper()
	var b strings.Builder
	for _, o := range objects {
		e, err := json.Marshal(map[string]any{"type": "MODIFIED", "object": o})
		if err != nil {
			t.Fatal(err)
		}
		b.Write(append(e, '\n'))
	}
	if err := os.WriteFile(file, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeD12 writes the files of d12.sh for r, and numbers its events in
// order unless they have numbers.
func writeD12(t *testing.T, r Refused) string {
	t.Helper()
	dir := t.TempDir()
	var log strings.Builder
	for i, e := range r.Record {
		if e.Seq == 0 {
			e.Seq = uint64(i + 1)
		}
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		log.WriteString(events.Prefix + string(b) + "\n")
	}
	pod, err := json.Marshal(r.Pod)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := json.Marshal(r.Claim)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"pod-before.json": string(pod), "claim-before.json": string(claim), "node-after.log": log.String()}
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	files["node-mark.txt"] = lines[len(lines)-1] + "\n"
	if r.Whole {
		files["watch-whole"] = ""
	}
	for name, s := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var pods []any
	for _, p := range r.Pods {
		pods = append(pods, p)
	}
	watchFile(t, filepath.Join(dir, "pods-watch.json"), pods...)
	return dir
}

func TestD12(t *testing.T) {
	cut := refused(t)
	cut.Whole = false
	lost := refused(t)
	lost.Record[1].Seq = 3
	granted := grantedToo(t)
	granted.Record[2].Seq = 4
	tests := []struct {
		name string
		r    Refused
		want []runjson.JudgmentResult
	}{
		{name: "stuck after the refusal", r: refused(t), want: []runjson.JudgmentResult{"holds", "holds", "fail", "fail"}},
		{name: "watch cut", r: cut, want: []runjson.JudgmentResult{"holds", "void", "void", "void"}},
		{name: "an event lost", r: lost, want: []runjson.JudgmentResult{"holds", "void", "fail", "fail"}},
		{name: "a CDI ID after a lost event", r: granted, want: []runjson.JudgmentResult{"holds", "fail", "fail", "fail"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obs, err := D12(writeD12(t, tt.r))
			if err != nil {
				t.Fatal(err)
			}
			if len(obs) != len(tt.want) {
				t.Fatalf("D12() gave %d observations, want %d", len(obs), len(tt.want))
			}
			for i, o := range obs {
				if o.Result != tt.want[i] {
					t.Errorf("%s = %s %q, want %s", o.Kind, o.Result, o.Reasons, tt.want[i])
				}
			}
		})
	}
}

// A file that cannot be read voids what needs it, and the rest is judged.
func TestD12Unread(t *testing.T) {
	granted := refused(t)
	granted.Record = append(granted.Record, result(t, "u1", "dra.voip/block=b1", ""))
	type results = [4]runjson.JudgmentResult
	for _, tc := range []struct {
		name, file    string
		r             Refused
		want          results
		verdict, kind string
	}{
		{"stuck, no Pod", "pod-before.json", refused(t), results{"void", "void", "void", "void"}, "INVALID", "d12-precondition"},
		{"stuck, no claim", "claim-before.json", refused(t), results{"void", "void", "void", "void"}, "INVALID", "d12-precondition"},
		{"stuck, no log", "node-after.log", refused(t), results{"void", "void", "fail", "fail"}, "INVALID", "d12-precondition"},
		{"stuck, no watch", "pods-watch.json", refused(t), results{"holds", "void", "void", "void"}, "INVALID", "d12-precondition"},
		{"granted, no Pod", "pod-before.json", granted, results{"void", "fail", "void", "void"}, "FAIL", "d12-setup"},
		{"granted, no watch", "pods-watch.json", granted, results{"holds", "fail", "void", "void"}, "FAIL", "d12-precondition"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeD12(t, tc.r)
			if err := os.Remove(filepath.Join(dir, tc.file)); err != nil {
				t.Fatal(err)
			}
			obs, err := D12(dir)
			if err != nil || len(obs) != len(tc.want) {
				t.Fatalf("D12() = %q, %v, want %d observations", obs, err, len(tc.want))
			}
			for i, o := range obs {
				if o.Result != tc.want[i] {
					t.Errorf("%s = %s %q, want %s", o.Kind, o.Result, o.Reasons, tc.want[i])
				}
			}
			if got := verdict(obs); got != tc.verdict || obs[0].Kind != tc.kind {
				t.Errorf("D12() = %s with %s, want %s with %s", got, obs[0].Kind, tc.verdict, tc.kind)
			}
		})
	}
}

// A log that was not read to its end can still show that the claim was
// given a device.
func TestD12CutLog(t *testing.T) {
	granted := refused(t)
	granted.Record = append(granted.Record, result(t, "u1", "dra.voip/block=b1", ""))
	for name, tc := range map[string]struct {
		r    Refused
		want string
	}{"refused": {refused(t), "INVALID"}, "granted": {granted, "FAIL"}} {
		dir := writeD12(t, tc.r)
		log, err := os.ReadFile(filepath.Join(dir, "node-after.log"))
		if err != nil {
			t.Fatal(err)
		}
		for _, tail := range []string{`failed to open log file "0.log"`, events.Prefix + "{\n"} {
			edit(t, dir, "node-after.log", string(log)+tail)
			if obs, err := D12(dir); err != nil || verdict(obs) != tc.want {
				t.Errorf("%s, then %q: D12() = %+v, %v, want %s", name, tail, obs, err, tc.want)
			}
		}
	}
}

// The log must have every line of node-mark.txt. One that ends before them
// hides what came last, and what it does show still fails.
func TestD12LogEndsBeforeMark(t *testing.T) {
	granted := refused(t)
	granted.Record = append(granted.Record, result(t, "u1", "dra.voip/block=b1", ""))
	for _, tc := range []struct {
		name string
		r    Refused
		cut  int                              // the lines that the log lost at its end
		mark func(last string) (string, bool) // node-mark.txt, if there
		want runjson.JudgmentResult
	}{
		{"whole", refused(t), 0, func(last string) (string, bool) { return last, true }, "holds"},
		{"last line gone", granted, 1, func(last string) (string, bool) { return last, true }, "void"},
		{"granted, a later line gone", granted, 0, func(last string) (string, bool) { return last + "later\n", true }, "fail"},
		{"one container's line gone", refused(t), 0, func(last string) (string, bool) { return last + "later\n", true }, "void"},
		{"empty mark", refused(t), 0, func(string) (string, bool) { return "\n", true }, "void"},
		{"no mark", refused(t), 0, func(string) (string, bool) { return "", false }, "void"},
	} {
		dir := writeD12(t, tc.r)
		b, err := os.ReadFile(filepath.Join(dir, "node-after.log"))
		if err != nil {
			t.Fatal(err)
		}
		lines := slices.Collect(strings.Lines(string(b)))
		edit(t, dir, "node-after.log", strings.Join(lines[:len(lines)-tc.cut], ""))
		if mark, there := tc.mark(lines[len(lines)-1]); there {
			edit(t, dir, "node-mark.txt", mark)
		} else if err := os.Remove(filepath.Join(dir, "node-mark.txt")); err != nil {
			t.Fatal(err)
		}
		obs, err := D12(dir)
		if err != nil {
			t.Fatal(err)
		}
		if o := obs[1]; o.Kind != "d12-safe-refusal" || o.Result != tc.want {
			t.Errorf("%s: %s = %s %q, want %s", tc.name, o.Kind, o.Result, o.Reasons, tc.want)
		}
	}
}

// A failed observation keeps why it is also void, as in G1.
func TestSafeRefusalFailedAndCut(t *testing.T) {
	r := refused(t)
	r.Record = append(r.Record, result(t, "u1", "dra.voip/block=b1", ""))
	r.Whole = false
	got := SafeRefusal(r)
	want := runjson.Reason("observation-requirement/d12-safe-refusal: the watch of the Pods did not run throughout")
	if got.Result != "fail" || !slices.Contains(got.Reasons, want) {
		t.Errorf("SafeRefusal() = %s %q, want fail with %q", got.Result, got.Reasons, want)
	}
}

// On the G2 path of the lab D12 is judged by the call after the window too,
// whose files say which set was a candidate, what M01's oracle says of the
// call and what it lost.
const (
	d12Call = `{"caseID": "M01", "start": "%s", "verdict": {"value": "PASS"}, "captureHealth": [{"capture": "tap-lm-worker-a"}, {"capture": "bridge", "ready": {"ok": true}, "stop": {"ok": true}, "drops": {"ok": true}}, {"capture": "tap-lm-ua-2", "ready": {"ok": true}, "stop": {"ok": true}, "drops": {"ok": true}}], "directions": [{"loss": {"endToEnd": {"denominator": 10, "lost": %d}}}, {"loss": {"endToEnd": {"denominator": 10, "lost": 0}}}]}`
	d12Set  = `{"spec": {"setID": %d, "claimUID": "%s", "candidate": %t}}`
)

func d12Sets(items ...string) string { return `{"items": [` + strings.Join(items, ",") + `]}` }

// writeD12Call writes a run of d12lab.sh with r, and with a call through
// relay-x.2 that passes and lost nothing, but for files. Until the test
// ends, the oracle's judgment of the call is what its run.json has.
func writeD12Call(t *testing.T, r Refused, files map[string]string) string {
	t.Helper()
	old := judgeCheck
	t.Cleanup(func() { judgeCheck = old })
	judgeCheck = func(dir string) (run runjson.Run, err error) {
		err = readJSON(filepath.Join(dir, "run.json"), &run)
		return run, err
	}
	c2, c3 := "c2", "c3"
	next := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-x.2", UID: "p2"}}
	next.Status.ResourceClaimStatuses = []corev1.PodResourceClaimStatus{{ResourceClaimName: &c2}}
	next.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	// A Pod made later that never was Ready is not the new relay.
	waiting := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-x.3", UID: "p3"}}
	waiting.Status.ResourceClaimStatuses = []corev1.PodResourceClaimStatus{{ResourceClaimName: &c3}}
	r.Pods = append(r.Pods, next, waiting)
	dir := writeD12(t, r)
	all := map[string]string{"install.txt": "g2 blocks=1 seed=7\n", "marks.tsv": "window-end\t240.5\n", "claims-after.json": `{"items": [{"metadata": {"name": "c2", "uid": "u2"}}]}`,
		"call-setauthorities.json": d12Sets(fmt.Sprintf(d12Set, 1, "u2", true), fmt.Sprintf(d12Set, 2, "", false)),
		"call/run.json":            fmt.Sprintf(d12Call, "1970-01-01T00:05:00Z", 0), "call/topology.json": `{"Sets": {"ua-a": 1}}`}
	maps.Copy(all, files)
	writeD12Files(t, dir, all)
	return dir
}

// A set that the revoked claim was given fails the run, whatever else is
// missing.
func TestD12RefusedSet(t *testing.T) {
	unprepared := refused(t) // its log ends before the Prepare's answer
	unprepared.Record = unprepared.Record[:len(unprepared.Record)-1]
	held := refused(t)
	held.Record[len(held.Record)-1] = result(t, "u1", "", "BlockHeld: b1")
	refusedSet := d12Sets(fmt.Sprintf(d12Set, 1, "u2", true), fmt.Sprintf(d12Set, 2, "u1", false))
	otherSet := map[string]string{"call/topology.json": `{"Sets": {"ua-a": 2}}`}
	noCall := map[string]string{"relay.exit": "1\n", "relay-setauthorities.json": refusedSet}
	setsOnly := map[string]string{"relay-setauthorities.json": refusedSet, "install.txt": "-", "call-setauthorities.json": "-", "call/run.json": "-", "call/topology.json": "-"}
	for _, tc := range []struct {
		name  string
		r     Refused
		gone  string // a file that is not there
		files map[string]string
		want  string
	}{
		{"whole", refused(t), "", nil, "FAIL"},
		{"no answer of the Prepare", unprepared, "", nil, "FAIL"},
		{"refused as held", held, "", nil, "FAIL"},
		{"no Pod", refused(t), "pod-before.json", nil, "FAIL"},
		{"no watch", refused(t), "pods-watch.json", nil, "FAIL"},
		{"no log", refused(t), "node-after.log", nil, "INVALID"},
		{"no claim", refused(t), "claim-before.json", nil, "INVALID"},
		{"a call to another set, no answer of the Prepare", unprepared, "", otherSet, "INVALID"},
		{"no call, no answer of the Prepare", unprepared, "", noCall, "FAIL"},
		{"no file of the call but relay-setauthorities.json", refused(t), "", setsOnly, "FAIL"},
		{"no call and no set of the refused claim, no answer of the Prepare", unprepared, "", map[string]string{"relay.exit": "1\n"}, "INVALID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := tc.files
			if files == nil {
				files = map[string]string{"call-setauthorities.json": refusedSet}
			}
			dir := writeD12Call(t, tc.r, files)
			if tc.gone != "" {
				if err := os.Remove(filepath.Join(dir, tc.gone)); err != nil {
					t.Fatal(err)
				}
			}
			if obs, err := D12(dir); err != nil || verdict(obs) != tc.want {
				t.Errorf("D12() = %+v, %v, want %s", obs, err, tc.want)
			}
		})
	}
}

// A watch that was cut may lack a relay that was Ready later.
func TestD12ServedCutWatch(t *testing.T) {
	dir := writeD12Call(t, refused(t), map[string]string{"call/topology.json": `{"Sets": {"ua-a": 2}}`})
	name := filepath.Join(dir, "pods-watch.json")
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, b[:len(b)-3], 0o644); err != nil {
		t.Fatal(err)
	}
	if got := callResults(t, dir); !slices.Equal(got, []runjson.JudgmentResult{"void", "holds"}) {
		t.Errorf("d12-served and d12-call are %q, want void and holds", got)
	}
}

func TestD12Call(t *testing.T) {
	const call, set, after = d12Call, d12Set, "1970-01-01T00:05:00Z"
	whole, lossy := fmt.Sprintf(call, after, 0), fmt.Sprintf(call, after, 1)
	judged := func(verdict string) string { return strings.Replace(whole, "PASS", verdict, 1) }
	// cut is run with the health check of the capture failed.
	cut := func(run, capture, check string) string {
		head, tail, _ := strings.Cut(run, `"`+capture+`"`)
		return head + `"` + capture + `"` + strings.Replace(tail, `"`+check+`": {"ok": true}`, `"`+check+`": {"ok": false}`, 1)
	}
	sets := d12Sets
	served := sets(fmt.Sprintf(set, 1, "u2", true), fmt.Sprintf(set, 2, "", false))
	refusedSet := sets(fmt.Sprintf(set, 1, "u2", true), fmt.Sprintf(set, 2, "u1", false))
	const no = "-" // no such file
	type results = []runjson.JudgmentResult
	for _, tt := range []struct {
		name  string
		files map[string]string
		want  results
	}{
		{"a call through the new relay", nil, results{"holds", "holds"}},
		{"a lost packet", map[string]string{"call/run.json": lossy}, results{"holds", "fail"}},
		{"a call that fails the oracle", map[string]string{"call/run.json": judged("FAIL")}, results{"holds", "fail"}},
		{"a call that fails the oracle, the sets cut", map[string]string{"call-setauthorities.json": served[:20], "call/run.json": judged("FAIL")}, results{"void", "fail"}},
		{"a call that the oracle cannot judge", map[string]string{"call/run.json": judged("INVALID")}, results{"holds", "void"}},
		{"a lost packet, no verdict of the oracle", map[string]string{"call/run.json": strings.Replace(lossy, "PASS", "INVALID", 1)}, results{"holds", "fail"}},
		{"a call without a loss count", map[string]string{"call/run.json": strings.Replace(whole, `"denominator": 10`, `"denominator": 0`, 1)}, results{"holds", "void"}},
		{"a lost packet, the bridge's capture with drops", map[string]string{"call/run.json": cut(lossy, "bridge", "drops")}, results{"holds", "void"}},
		{"a lost packet, the bridge's capture with drops, no verdict of the oracle", map[string]string{"call/run.json": strings.Replace(cut(lossy, "bridge", "drops"), "PASS", "INVALID", 1)}, results{"holds", "void"}},
		{"a lost packet, the bridge's capture not ready", map[string]string{"call/run.json": cut(lossy, "bridge", "ready")}, results{"holds", "void"}},
		{"a lost packet, the bridge's capture stopped early", map[string]string{"call/run.json": cut(lossy, "bridge", "stop")}, results{"holds", "void"}},
		{"a lost packet, a UA's tap with drops", map[string]string{"call/run.json": cut(lossy, "tap-lm-ua-2", "drops")}, results{"holds", "fail"}},
		{"a lost packet, a UA's tap with drops, no verdict of the oracle", map[string]string{"call/run.json": strings.Replace(cut(lossy, "tap-lm-ua-2", "drops"), "PASS", "INVALID", 1)}, results{"holds", "fail"}},
		{"no lost packet, the bridge's capture with drops", map[string]string{"call/run.json": cut(whole, "bridge", "drops")}, results{"holds", "void"}},
		{"no lost packet, no capture of the bridge", map[string]string{"call/run.json": strings.Replace(whole, `"bridge"`, `"tap-lm-cp"`, 1)}, results{"holds", "void"}},
		{"a call that fails the oracle, the bridge's capture with drops", map[string]string{"call/run.json": cut(judged("FAIL"), "bridge", "drops")}, results{"holds", "fail"}},
		{"a call of another case that fails the oracle", map[string]string{"call/run.json": strings.Replace(judged("FAIL"), "M01", "M02", 1)}, results{"holds", "void"}},
		{"a call of another case", map[string]string{"call/run.json": strings.Replace(whole, "M01", "M02", 1)}, results{"holds", "void"}},
		{"a lost packet, the sets cut", map[string]string{"call-setauthorities.json": served[:20], "call/run.json": lossy}, results{"void", "fail"}},
		{"a set of the refused claim", map[string]string{"call-setauthorities.json": refusedSet}, results{"fail", "holds"}},
		{"a set of the refused claim, the call cut", map[string]string{"call-setauthorities.json": refusedSet, "call/run.json": whole[:20]}, results{"fail", "void"}},
		{"a call to another set", map[string]string{"call/topology.json": `{"Sets": {"ua-a": 2}}`}, results{"fail", "holds"}},
		{"a call to another set, the marks missing", map[string]string{"call/topology.json": `{"Sets": {"ua-a": 2}}`, "marks.tsv": no}, results{"fail", "holds"}},
		{"no topology", map[string]string{"call/topology.json": no}, results{"void", "holds"}},
		{"the topology cut", map[string]string{"call/topology.json": `{"Sets": {"ua`}, results{"void", "holds"}},
		{"a topology without the caller", map[string]string{"call/topology.json": `{}`}, results{"void", "holds"}},
		{"a candidate of an unknown claim", map[string]string{"call-setauthorities.json": sets(fmt.Sprintf(set, 1, "old", true))}, results{"void", "holds"}},
		{"a candidate without a claim", map[string]string{"call-setauthorities.json": sets(fmt.Sprintf(set, 1, "", true))}, results{"void", "holds"}},
		{"the new claim's set no candidate", map[string]string{"call-setauthorities.json": sets(fmt.Sprintf(set, 1, "u2", false), fmt.Sprintf(set, 2, "u3", true))}, results{"void", "holds"}},
		{"two candidates", map[string]string{"call-setauthorities.json": sets(fmt.Sprintf(set, 1, "u2", true), fmt.Sprintf(set, 2, "u3", true))}, results{"void", "holds"}},
		{"no claims", map[string]string{"claims-after.json": no}, results{"void", "holds"}},
		{"a call before the window's end", map[string]string{"call/run.json": fmt.Sprintf(call, "1970-01-01T00:01:00Z", 0)}, results{"void", "holds"}},
		{"no marks", map[string]string{"marks.tsv": no}, results{"void", "holds"}},
		{"empty marks", map[string]string{"marks.tsv": ""}, results{"void", "holds"}},
		{"no files", map[string]string{"call-setauthorities.json": no, "claims-after.json": no, "marks.tsv": no, "call/run.json": no, "call/topology.json": no}, results{"void", "void"}},
		{"empty files", map[string]string{"call-setauthorities.json": "", "claims-after.json": "", "call/run.json": "", "call/topology.json": ""}, results{"void", "void"}},
		{"a lost packet, no install.txt", map[string]string{"install.txt": no, "call/run.json": lossy}, results{"holds", "fail"}},
		{"a lost packet, install.txt empty", map[string]string{"install.txt": "", "call/run.json": lossy}, results{"void", "fail"}},
		{"install.txt cut", map[string]string{"install.txt": "g2 blocks"}, results{"void", "holds"}},
		{"the watch cut", map[string]string{"pods-watch.json": "{"}, results{"void", "holds"}},
		{"a set of the refused claim, the watch cut", map[string]string{"call-setauthorities.json": refusedSet, "pods-watch.json": "{"}, results{"fail", "holds"}},
		{"a lost packet, no claim read", map[string]string{"claim-before.json": "{", "call/run.json": lossy}, results{"void", "fail"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeD12Call(t, refused(t), tt.files)
			if got := callResults(t, dir); !slices.Equal(got, tt.want) {
				t.Errorf("d12-served and d12-call are %q, want %q", got, tt.want)
			}
		})
	}
}

// Without a call, relay.exit is a fail only when the Pods, claims and sets
// read with it show no Ready new relay whose set is a candidate, or a set of
// the refused claim.
func TestD12NoCandidate(t *testing.T) {
	const (
		pod  = `{"kind": "List", "items": [{"metadata": {"uid": "p1"}, "status": {"conditions": [{"type": "Ready", "status": "True"}], "resourceClaimStatuses": [{"name": "e", "resourceClaimName": "c"}]}}, {"metadata": {"uid": "p2"}, "status": {"conditions": [{"type": "Ready", "status": "%s"}], "resourceClaimStatuses": [{"name": "e", "resourceClaimName": "c2"}]}}]}`
		set  = `{"kind": "List", "items": [{"spec": {"claimUID": "%s", "candidate": %t, "revision": 2}, "status": {"revision": %d, "readBack": "%s"}}]}`
		none = "-"
	)
	ready, applied := fmt.Sprintf(pod, "True"), fmt.Sprintf(set, "u2", true, 2, "Matched")
	other := fmt.Sprintf(set, "u3", true, 2, "Matched")
	refusedToo := strings.Replace(applied, `[`, `[{"spec": {"claimUID": "u1", "setID": 1}}, `, 1)
	for _, tt := range []struct {
		name  string
		files map[string]string
		want  runjson.JudgmentResult
	}{
		{"a Ready relay whose set is a candidate", nil, "void"},
		{"relay-x alone Ready", map[string]string{"relay-pods.json": fmt.Sprintf(pod, "False")}, "fail"},
		{"relay-x alone Ready, no other file", map[string]string{"relay-pods.json": fmt.Sprintf(pod, "False"), "relay-claims.json": none, "relay-setauthorities.json": none}, "fail"},
		{"no candidate", map[string]string{"relay-setauthorities.json": fmt.Sprintf(set, "u2", false, 2, "Matched")}, "fail"},
		{"no candidate, no other file", map[string]string{"relay-setauthorities.json": fmt.Sprintf(set, "u2", false, 2, "Matched"), "relay-pods.json": none, "relay-claims.json": none}, "fail"},
		{"an old revision", map[string]string{"relay-setauthorities.json": fmt.Sprintf(set, "u2", true, 1, "Matched")}, "fail"},
		{"read back otherwise", map[string]string{"relay-setauthorities.json": fmt.Sprintf(set, "u2", true, 2, "Mismatched")}, "fail"},
		{"a candidate of another claim", map[string]string{"relay-setauthorities.json": other}, "fail"},
		{"a candidate of another claim, install.txt cut", map[string]string{"relay-setauthorities.json": other, "install.txt": "g"}, "fail"},
		{"a candidate of another claim, no claims", map[string]string{"relay-setauthorities.json": other, "relay-claims.json": none}, "void"},
		{"a claim not in the list", map[string]string{"relay-setauthorities.json": other, "relay-claims.json": `{"kind": "List", "items": []}`}, "void"},
		{"a set of the refused claim beside the candidate", map[string]string{"relay-setauthorities.json": refusedToo}, "fail"},
		{"a set of the refused claim, no Pods", map[string]string{"relay-setauthorities.json": refusedToo, "relay-pods.json": none}, "fail"},
		{"a set without a claim, the refused claim cut", map[string]string{"relay-setauthorities.json": strings.Replace(applied, `[`, `[{"spec": {"setID": 1}}, `, 1), "claim-before.json": "{"}, "void"},
		{"no Pods", map[string]string{"relay-pods.json": none}, "void"},
		{"the Pods cut", map[string]string{"relay-pods.json": ready[:40]}, "void"},
		{"no sets", map[string]string{"relay-setauthorities.json": none}, "void"},
		{"the sets empty", map[string]string{"relay-setauthorities.json": ""}, "void"},
		{"no list of Pods", map[string]string{"relay-pods.json": `{"kind": "Status", "status": "Failure"}`}, "void"},
		{"no list of sets", map[string]string{"relay-setauthorities.json": "{}"}, "void"},
		{"no files", map[string]string{"relay-pods.json": none, "relay-claims.json": none, "relay-setauthorities.json": none}, "void"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeD12(t, refused(t))
			files := map[string]string{"install.txt": "g2 blocks=1 seed=7\n", "relay.exit": "1\n", "relay-pods.json": ready,
				"relay-claims.json": `{"kind": "List", "items": [{"metadata": {"name": "c2", "uid": "u2"}}]}`, "relay-setauthorities.json": applied}
			maps.Copy(files, tt.files)
			writeD12Files(t, dir, files)
			if got := callResults(t, dir); !slices.Equal(got, []runjson.JudgmentResult{tt.want}) {
				t.Errorf("the call's observations are %q, want %s", got, tt.want)
			}
		})
	}
}

// A run without the G2 path, on kind or on the lab before D12 had a call,
// has no observation of one. A directory in place of install.txt cannot be
// read.
func TestD12NoCall(t *testing.T) {
	for _, tt := range []struct {
		name, install string
		want          int
	}{{"kind", "-", 0}, {"the lab without G2", "blocks=1\n", 0}, {"install.txt empty", "", 2}, {"install.txt cut", "blocks=1", 2}} {
		dir := writeD12(t, refused(t))
		writeD12Files(t, dir, map[string]string{"install.txt": tt.install})
		if got := callResults(t, dir); len(got) != tt.want || slices.Contains(got, "holds") {
			t.Errorf("%s: the call's observations are %q, want %d void", tt.name, got, tt.want)
		}
	}
	dir := writeD12(t, refused(t))
	if err := os.Mkdir(filepath.Join(dir, "install.txt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := callResults(t, dir); !slices.Equal(got, []runjson.JudgmentResult{"void", "void"}) {
		t.Errorf("an install.txt that cannot be read gives %q, want two voids", got)
	}
}

// writeD12Files writes files into dir, but none for "-".
func writeD12Files(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, b := range files {
		if b == "-" {
			continue
		}
		if err := errors.Join(os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755), os.WriteFile(filepath.Join(dir, name), []byte(b), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
}

// callResults are the results after D12's four of the refusal.
func callResults(t *testing.T, dir string) []runjson.JudgmentResult {
	t.Helper()
	obs, err := D12(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []runjson.JudgmentResult
	for _, o := range obs[4:] {
		got = append(got, o.Result)
	}
	return got
}
