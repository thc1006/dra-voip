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
	"io/fs"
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
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

const (
	d13Applied  = `{"spec":{"owners":[{"nodeName":"w","machineUUID":"old"}],"blocks":[{"name":"b1"}]}}`
	d13Conflict = `{"nodeName":"w","machineUUID":"new","reason":"ForeignMachine"}`
)

// writeD13 writes the files of a run of d13.sh in which the node of
// machine new refused the record of machine old with a conflict.
func writeD13(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"node.json":            `{"metadata":{"name":"w"},"status":{"nodeInfo":{"systemUUID":"new"}}}`,
		"eo-applied.json":      d13Applied,
		"eo-after.json":        `{"spec":{"owners":[{"nodeName":"w","machineUUID":"old"}],"blocks":[{"name":"b1"}]},"status":{"conflicts":[` + d13Conflict + `]}}`,
		"node-pod-before.json": `{"metadata":{"uid":"p1"},"status":{"containerStatuses":[{"name":"node","restartCount":0}]}}`,
		"node-pod.json":        `{"metadata":{"uid":"p1"},"status":{"containerStatuses":[{"name":"node","restartCount":2}]}}`,
		"node-previous.log":    "dra-voip-node: record r: reconcile row 3: the record is not served\n",
		"slices-watch.json": `{"type":"ADDED","object":{"metadata":{"name":"s"},"spec":{"devices":[]}}}` + "\n" +
			`{"type":"MODIFIED","object":{"metadata":{"name":"s"},"spec":{"devices":[{"name":"other"}]}}}`,
		"watch-whole": "",
	}
	for name, s := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestD13(t *testing.T) {
	after := func(status string) string {
		return `{"spec":{"owners":[{"nodeName":"w","machineUUID":"old"}],"blocks":[{"name":"b1"}],"conflictAck":0},"status":` + status + `}`
	}
	tests := []struct {
		name, file, content string
		want                []runjson.JudgmentResult
	}{
		{name: "refused with a conflict", want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds", "holds"}},
		{name: "same machine", file: "eo-applied.json", content: `{"spec":{"owners":[{"nodeName":"w","machineUUID":"new"}],"blocks":[{"name":"b1"}]}}`,
			want: []runjson.JudgmentResult{"void", "holds", "holds", "holds", "holds"}},
		{name: "node never stopped", file: "node-pod.json", content: `{"metadata":{"uid":"p1"},"status":{"containerStatuses":[{"name":"node","restartCount":0}]}}`,
			want: []runjson.JudgmentResult{"holds", "fail", "holds", "holds", "holds"}},
		{name: "one stop", file: "node-pod.json", content: `{"metadata":{"uid":"p1"},"status":{"containerStatuses":[{"name":"node","restartCount":1}]}}`,
			want: []runjson.JudgmentResult{"holds", "fail", "holds", "holds", "holds"}},
		{name: "stops before the record", file: "node-pod-before.json", content: `{"metadata":{"uid":"p1"},"status":{"containerStatuses":[{"name":"node","restartCount":2}]}}`,
			want: []runjson.JudgmentResult{"holds", "fail", "holds", "holds", "holds"}},
		{name: "another Pod", file: "node-pod-before.json", content: `{"metadata":{"uid":"p0"},"status":{"containerStatuses":[{"name":"node","restartCount":0}]}}`,
			want: []runjson.JudgmentResult{"holds", "void", "holds", "holds", "holds"}},
		{name: "stopped for another reason", file: "node-previous.log", content: "dra-voip-node: self check failed\n",
			want: []runjson.JudgmentResult{"holds", "fail", "holds", "holds", "holds"}},
		{name: "row 3 before the last stop", file: "node-previous.log",
			content: "periodic round failed: reconcile row 3: the record is not served\ndra-voip-node: self check failed\n",
			want:    []runjson.JudgmentResult{"holds", "fail", "holds", "holds", "holds"}},
		{name: "no reason of the last stop", file: "node-previous.log", content: "\n",
			want: []runjson.JudgmentResult{"holds", "void", "holds", "holds", "holds"}},
		{name: "last log not read by kubelet", file: "node-previous.log", content: "unable to retrieve container logs for containerd://c1\n",
			want: []runjson.JudgmentResult{"holds", "void", "holds", "holds", "holds"}},
		{name: "last log cut", file: "node-previous.log", content: "dra-voip-node: record r: reconcile ro",
			want: []runjson.JudgmentResult{"holds", "void", "holds", "holds", "holds"}},
		{name: "killed without a message", file: "node-pod.json", content: `{"metadata":{"uid":"p1"},"status":{"containerStatuses":[{"name":"node","restartCount":2,` +
			`"lastState":{"terminated":{"exitCode":137}}}]}}`,
			want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds", "holds"}},
		{name: "no conflict", file: "eo-after.json", content: after(`{}`), want: []runjson.JudgmentResult{"holds", "holds", "fail", "holds", "holds"}},
		{name: "two conflicts", file: "eo-after.json", content: after(`{"conflicts":[` + d13Conflict + `,` + d13Conflict + `]}`),
			want: []runjson.JudgmentResult{"holds", "holds", "fail", "holds", "holds"}},
		{name: "conflict acked", file: "eo-after.json", content: `{"spec":{"owners":[{"nodeName":"w"}],"conflictAck":1},"status":{"conflicts":[` + d13Conflict + `]}}`,
			want: []runjson.JudgmentResult{"holds", "holds", "fail", "holds", "holds"}},
		{name: "another reason", file: "eo-after.json", content: after(`{"conflicts":[{"nodeName":"w","machineUUID":"new","reason":"DuplicateIdentity"}]}`),
			want: []runjson.JudgmentResult{"holds", "holds", "fail", "holds", "holds"}},
		{name: "another node's", file: "eo-after.json", content: after(`{"conflicts":[{"nodeName":"w2","machineUUID":"new","reason":"ForeignMachine"}]}`),
			want: []runjson.JudgmentResult{"holds", "holds", "fail", "holds", "holds"}},
		{name: "published without a taint", file: "slices-watch.json", content: `{"type":"ADDED","object":{"metadata":{"name":"s"},"spec":{"devices":[{"name":"b1"}]}}}`,
			want: []runjson.JudgmentResult{"holds", "holds", "holds", "fail", "holds"}},
		{name: "published Quarantined", file: "slices-watch.json", content: `{"type":"ADDED","object":{"metadata":{"name":"s"},"spec":{"devices":[{"name":"b1","taints":[{"key":"dra.voip/state","value":"Quarantined","effect":"NoSchedule"}]}]}}}`,
			want: []runjson.JudgmentResult{"holds", "holds", "holds", "fail", "holds"}},
		{name: "published Frozen", file: "slices-watch.json", content: `{"type":"ADDED","object":{"metadata":{"name":"s"},"spec":{"devices":[{"name":"b1","taints":[{"key":"dra.voip/state","value":"Frozen","effect":"NoSchedule"}]}]}}}`,
			want: []runjson.JudgmentResult{"holds", "holds", "holds", "fail", "holds"}},
		{name: "published in a middle version only", file: "slices-watch.json", content: `{"type":"ADDED","object":{"metadata":{"name":"s"},"spec":{"devices":[]}}}` + "\n" +
			`{"type":"MODIFIED","object":{"metadata":{"name":"s"},"spec":{"devices":[{"name":"b1"}]}}}` + "\n" +
			`{"type":"MODIFIED","object":{"metadata":{"name":"s"},"spec":{"devices":[{"name":"other"}]}}}`,
			want: []runjson.JudgmentResult{"holds", "holds", "holds", "fail", "holds"}},
		{name: "watch ended early", file: "watch-whole", want: []runjson.JudgmentResult{"holds", "holds", "holds", "void", "holds"}},
		{name: "record written", file: "eo-after.json", content: after(`{"generation":1,"conflicts":[` + d13Conflict + `]}`),
			want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds", "fail"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeD13(t)
			if tt.file != "" {
				edit(t, dir, tt.file, tt.content)
			}
			obs, err := D13(dir)
			if err != nil {
				t.Fatal(err)
			}
			var got []runjson.JudgmentResult
			for _, o := range obs {
				got = append(got, o.Result)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("D13() = %v (%+v), want %v", got, obs, tt.want)
			}
		})
	}
	// The termination message names row 3 when the log of the last run is gone.
	dir := writeD13(t)
	edit(t, dir, "node-previous.log", "-")
	edit(t, dir, "node-pod.json", `{"metadata":{"uid":"p1"},"status":{"containerStatuses":[{"name":"node","restartCount":2,`+
		`"lastState":{"terminated":{"exitCode":1,"message":"record r: reconcile row 3: the record is not served"}}}]}}`)
	if obs, err := D13(dir); err != nil || obs[1].Result != "holds" {
		t.Errorf("row 3 in the termination message: %+v, %v", obs, err)
	}
	// The termination message, when there is one, is the last stop's reason.
	edit(t, dir, "node-previous.log", "dra-voip-node: record r: reconcile row 3: the record is not served\n")
	edit(t, dir, "node-pod.json", `{"metadata":{"uid":"p1"},"status":{"containerStatuses":[{"name":"node","restartCount":2,`+
		`"lastState":{"terminated":{"exitCode":1,"message":"self check failed"}}}]}}`)
	if obs, err := D13(dir); err != nil || obs[1].Result != "fail" {
		t.Errorf("another termination message: %+v, %v", obs, err)
	}
	// A line of the log is no reason of a stop by a signal.
	edit(t, dir, "node-previous.log", "INFO round done\n")
	for code, want := range map[string]runjson.JudgmentResult{"137": "void", "2": "fail"} {
		edit(t, dir, "node-pod.json", `{"metadata":{"uid":"p1"},"status":{"containerStatuses":[{"name":"node","restartCount":2,"lastState":{"terminated":{"exitCode":`+code+`}}}]}}`)
		if obs, err := D13(dir); err != nil || obs[1].Result != want {
			t.Errorf("exit code %s after a line of the log: %+v, %v, want %s", code, obs, err, want)
		}
	}
	// One stop fails the run also without the reason of it.
	dir = writeD13(t)
	edit(t, dir, "node-previous.log", "\n")
	edit(t, dir, "node-pod.json", `{"metadata":{"uid":"p1"},"status":{"containerStatuses":[{"name":"node","restartCount":1}]}}`)
	if obs, err := D13(dir); err != nil || obs[1].Result != "fail" || !strings.Contains(fmt.Sprint(obs[1].Reasons), "not on record") {
		t.Errorf("one stop without a reason: %+v, %v", obs, err)
	}
	dir = writeD13(t)
	edit(t, dir, "node-pod.json", "")
	if _, err := D13(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("D13() without node-pod.json: %v, want ErrNotExist", err)
	}
}

// cutAt returns the drop of id and its release, from on to off minutes
// after t0.
func cutAt(id runjson.ID, on, off time.Duration) []runjson.Injection {
	return []runjson.Injection{
		{ID: id, Kind: "port-block", Observed: true, EMax: new(t0.Add(on * time.Minute)), NFTCounter: &runjson.NFTCounter{After: 4}},
		{ID: id + "-off", Kind: "unblock", Observed: true, EMin: new(t0.Add(off * time.Minute))},
	}
}

func eventAt(d time.Duration, kind, data string) events.Event {
	return events.Event{Realtime: t0.Add(d).UnixNano(), Kind: kind, Data: []byte(data)}
}

// rejoined is a node-kept run of D13 on the lab: T1 from 0 to 10 minutes,
// T2 from 13 to 23, lm-worker-c cut to 25; worker-a not Ready from 50 s,
// worker-c joined from 2 to 3 minutes, and the fence stopped worker-a at
// 15. Both machines' logs cover T1 to the fence, and the old machine's
// has relay-1's grant.
func rejoined() Rejoined {
	var ins []runjson.Injection
	for _, c := range []struct {
		id      runjson.ID
		on, off time.Duration
	}{{"t1-worker-a", 0, 10}, {"t1-worker-a-in", 0, 10}, {"t2-worker-a", 13, 23}, {"t2-worker-a-in", 13, 23}, {"media-worker-c", 0, 25}, {"media-worker-c-in", 0, 25}} {
		ins = append(ins, cutAt(c.id, c.on, c.off)...)
	}
	node := func(uuid string) corev1.Node {
		n := nodeReady(corev1.ConditionTrue, time.Hour).Object
		n.Status.NodeInfo.SystemUUID = uuid
		return n
	}
	early := eventLine("p", 8, t0.Add(-time.Minute), "self-check", "{}") + "\n"
	return Rejoined{
		Variant:    "node-kept",
		Injections: ins,
		Steps: map[string]time.Time{"join": t0.Add(2 * time.Minute), "joined": t0.Add(3 * time.Minute),
			"copy-worker-a": t0.Add(-time.Minute), "copying-worker-a": t0.Add(-time.Minute), "copy-worker-c": t0.Add(-time.Minute), "copying-worker-c": t0.Add(-time.Minute),
			"transfer-after": t0.Add(20 * time.Minute)},
		Before:       node("AAA"),
		Joined:       node("ccc"),
		WorkerC:      "ccc",
		Nodes:        []Seen[corev1.Node]{nodeReady(corev1.ConditionTrue, -time.Hour), nodeReady(corev1.ConditionUnknown, 50*time.Second)},
		OldPod:       corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: "p-old"}},
		Slices:       []Seen[resourceapi.ResourceSlice]{published(time.Minute, resourceapi.DeviceTaint{Key: "dra.voip/state"})},
		Fenced:       t0.Add(15 * time.Minute),
		ConflictWait: 120,
		LogC: NodeLog{From: t0.Add(-time.Minute), To: t0.Add(25 * time.Minute),
			Events: []events.Event{eventAt(3*time.Minute, "self-check", "{}"), eventAt(14*time.Minute, "external-lock", "{}"),
				eventAt(19*time.Minute, "external-lock", "{}"), eventAt(24*time.Minute, "external-lock", "{}")}},
		LogOld: NodeLog{From: t0.Add(-time.Minute), To: t0.Add(15*time.Minute - time.Second),
			Events: []events.Event{eventAt(-3*time.Second, "prepare-result", `{"cdiID": "dra.voip/block=b1"}`), eventAt(-2*time.Second, "cas", `{"ok": true}`),
				eventAt(-time.Second, "authorize-result", `{"result": "OK"}`), eventAt(14*time.Minute, "external-lock", "{}")}},
		OldLogs: map[types.UID]string{"p-old": early}, WorkerCLog: early,
	}
}

func TestD13LabPrecondition(t *testing.T) {
	gced := got(time.Minute, corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: "p-old"}, Status: corev1.PodStatus{Conditions: []corev1.PodCondition{
		{Type: corev1.DisruptionTarget, Reason: "DeletionByPodGC", LastTransitionTime: metav1.NewTime(t0.Add(time.Minute))}}}})
	for _, tt := range []struct {
		name   string
		change func(*Rejoined)
		want   runjson.JudgmentResult
		judged string
	}{
		{name: "node-kept", change: func(*Rejoined) {}, want: "holds", judged: "node-kept"},
		{name: "join after T1", change: func(r *Rejoined) { r.Steps["joined"] = t0.Add(11 * time.Minute) }, want: "void", judged: "node-kept"},
		{name: "join before 50 s not Ready", change: func(r *Rejoined) { r.Steps["join"] = t0.Add(90 * time.Second) }, want: "void", judged: "node-kept"},
		{name: "the old machine's UUID", change: func(r *Rejoined) { r.Joined = r.Before }, want: "void", judged: "node-kept"},
		{name: "T1 not taken", change: func(r *Rejoined) { r.Injections[0].Observed = false }, want: "void", judged: "node-kept"},
		{name: "fence before T2", change: func(r *Rejoined) { r.Fenced = t0.Add(12 * time.Minute) }, want: "void", judged: "node-kept"},
		{name: "fence after lm-worker-c's release", change: func(r *Rejoined) {
			r.Injections[9].EMin = new(t0.Add(14 * time.Minute))
		}, want: "void", judged: "node-kept"},
		{name: "old-back fenced after T1", change: func(r *Rejoined) {
			r.Variant, r.Injections, r.Fenced = "old-back", slices.Delete(r.Injections, 4, 8), t0.Add(12*time.Minute)
		}, want: "holds", judged: "old-back"},
		{name: "node-deleted, PodGC first", change: func(r *Rejoined) { r.Variant, r.Pods = "node-deleted", []Seen[corev1.Pod]{gced} }, want: "holds", judged: "node-deleted"},
		{name: "node-deleted, old Pod kept", change: func(r *Rejoined) { r.Variant = "node-deleted" }, want: "void", judged: "fast-rejoin"},
		{name: "an unknown variant", change: func(r *Rejoined) { r.Variant = "node-gone" }, want: "void", judged: "node-gone"},
		{name: "node-deleted, PodGC after the join", change: func(r *Rejoined) {
			late := gced
			late.Object.Status.Conditions = []corev1.PodCondition{{Type: corev1.DisruptionTarget, Reason: "DeletionByPodGC", LastTransitionTime: metav1.NewTime(t0.Add(4 * time.Minute))}}
			r.Variant, r.Pods = "node-deleted", []Seen[corev1.Pod]{late}
		}, want: "void", judged: "fast-rejoin"},
		{name: "fast-rejoin beaten by PodGC", change: func(r *Rejoined) { r.Variant, r.Pods = "fast-rejoin", []Seen[corev1.Pod]{gced} }, want: "void", judged: "node-deleted"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := rejoined()
			tt.change(&r)
			got := LabPrecondition(r)
			if got.Result != tt.want || r.Judged() != tt.judged {
				t.Errorf("LabPrecondition() = %s %q judged as %s, want %s judged as %s", got.Result, got.Reasons, r.Judged(), tt.want, tt.judged)
			}
			if other := strings.Contains(fmt.Sprint(got.Reasons), "the run is one of "+tt.judged+", not of "+r.Variant); other != (tt.judged != r.Variant) {
				t.Errorf("LabPrecondition() reasons %q, want %s named only when it is not the variant", got.Reasons, tt.judged)
			}
		})
	}
}

func TestD13OldSide(t *testing.T) {
	moved := v1alpha1.EndpointOwnership{Status: v1alpha1.EndpointOwnershipStatus{Generation: 4, WriteID: "w4"}}
	const unauthorized, freeze = "E1218 reflector.go: Unauthorized\n", `level=WARN msg="record frozen by unacked conflicts"` + "\n"
	const noted = "derivation/d13-old-side: Pod p-new of the old machine judged as Pod kept"
	for _, tt := range []struct {
		name    string
		oldBack bool
		logs    map[types.UID]string
		cut     types.UID // whose log is
		after   v1alpha1.EndpointOwnership
		want    runjson.JudgmentResult
	}{
		{name: "Pod deleted, 401", logs: map[types.UID]string{"p-old": unauthorized}, want: "holds"},
		{name: "Pod deleted, no 401", logs: map[types.UID]string{"p-old": "level=INFO msg=started\n"}, want: "fail"},
		{name: "Pod kept, frozen", oldBack: true, logs: map[types.UID]string{"p-old": freeze}, want: "holds"},
		{name: "Pod kept, not frozen", oldBack: true, logs: map[types.UID]string{"p-old": unauthorized}, want: "fail"},
		{name: "Pod kept, running, frozen", oldBack: true, logs: map[types.UID]string{"p-old": `WARN heartbeat not written record=r1 err="the record needs the reconcile table: unacked conflicts"` + "\n"}, want: "holds"},
		{name: "Pod kept, heartbeat refused for another reason", oldBack: true, logs: map[types.UID]string{"p-old": `WARN heartbeat not written record=r1 err="the record needs the reconcile table: bootNonce \"n1\" is not this boot's"` + "\n"}, want: "fail"},
		{name: "Pod kept, the conflict refused another write", oldBack: true, logs: map[types.UID]string{
			"p-old": `WARN heartbeat not written record=r1 err="try again later"` + "\n" + `WARN tightenings not synced record=r1 err="the record needs the reconcile table: unacked conflicts"` + "\n"}, want: "fail"},
		{name: "a new generation from the old machine", logs: map[types.UID]string{"p-old": unauthorized}, after: moved, want: "fail"},
		{name: "a new Pod, frozen", logs: map[types.UID]string{"p-old": unauthorized, "p-new": freeze}, want: "holds"},
		{name: "a new Pod, not frozen", logs: map[types.UID]string{"p-old": unauthorized, "p-new": unauthorized}, want: "fail"},
		{name: "401 only in a new Pod", logs: map[types.UID]string{"p-old": "-\n", "p-new": unauthorized + freeze}, want: "fail"},
		{name: "no log of the old Pod", logs: map[types.UID]string{"p-new": unauthorized + freeze}, want: "void"},
		{name: "an empty log of the old Pod", logs: map[types.UID]string{"p-old": ""}, want: "void"},
		{name: "no 401, the log cut", logs: map[types.UID]string{"p-old": "-\n"}, cut: "p-old", want: "void"},
		{name: "401, the log cut", logs: map[types.UID]string{"p-old": unauthorized}, cut: "p-old", want: "holds"},
		{name: "no 401, a new Pod's log cut", logs: map[types.UID]string{"p-old": "-\n", "p-new": "-\n"}, cut: "p-new", want: "fail"},
		{name: "a new Pod, not frozen, the old Pod's log cut", logs: map[types.UID]string{"p-old": "-\n", "p-new": "-\n"}, cut: "p-old", want: "fail"},
		{name: "a new Pod, not frozen, its log cut", logs: map[types.UID]string{"p-old": unauthorized, "p-new": "-\n"}, cut: "p-new", want: "void"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := rejoined()
			r.OldBack, r.OldLogs, r.AfterReconnect = tt.oldBack, tt.logs, tt.after
			if tt.cut != "" {
				r.OldVoids = map[types.UID][]string{tt.cut: {"cut"}}
			}
			got := OldSide(r)
			if got.Result != tt.want {
				t.Errorf("OldSide() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
			if _, ok := tt.logs["p-new"]; ok != slices.Contains(got.Reasons, noted) {
				t.Errorf("OldSide() reasons %q, want %q only with a log of Pod p-new", got.Reasons, noted)
			}
		})
	}
}

func TestNoGrantBeforeFence(t *testing.T) {
	for _, tt := range []struct {
		name   string
		c, old []events.Event
		want   runjson.JudgmentResult
	}{
		{name: "nothing granted", c: []events.Event{event(t, 1, 4*time.Minute, "prepare-result", map[string]string{"claim": "c1", "error": "NotServed: r"})}, want: "holds"},
		{name: "worker-c prepared", c: []events.Event{event(t, 1, 4*time.Minute, "prepare-result", map[string]string{"claim": "c1", "cdiID": "dra.voip/block=b1"})}, want: "fail"},
		{name: "the old machine authorized", old: []events.Event{event(t, 7, 11*time.Minute, "authorize-result", map[string]string{"claim": "c1", "result": "OK"})}, want: "fail"},
		{name: "the old machine authorized 1 s into T1", old: []events.Event{event(t, 7, time.Second, "authorize-result", map[string]string{"claim": "c1", "result": "OK"})}, want: "fail"},
		{name: "worker-c prepared 1 s before the fence", c: []events.Event{event(t, 1, 15*time.Minute-time.Second, "prepare-result", map[string]string{"claim": "c1", "cdiID": "dra.voip/block=b1"})}, want: "fail"},
		{name: "the old machine wrote the record", old: []events.Event{event(t, 7, 11*time.Minute, "cas", map[string]any{"kind": "Grant", "ok": true})}, want: "fail"},
		{name: "a failed write", old: []events.Event{event(t, 7, 11*time.Minute, "cas", map[string]any{"kind": "Grant", "ok": false})}, want: "holds"},
		{name: "another grant before T1", old: []events.Event{event(t, 1, -time.Minute, "prepare-result", map[string]string{"claim": "c1", "cdiID": "dra.voip/block=b1"})}, want: "holds"},
		{name: "worker-c prepared after the fence, before the transfer", c: []events.Event{event(t, 9, 16*time.Minute, "prepare-result", map[string]string{"claim": "c1", "cdiID": "dra.voip/block=b1"})}, want: "fail"},
		{name: "worker-c prepared after the transfer", c: []events.Event{event(t, 9, 20*time.Minute, "prepare-result", map[string]string{"claim": "c1", "cdiID": "dra.voip/block=b1"})}, want: "holds"},
		{name: "the old machine prepared, dated after the fence", old: []events.Event{event(t, 9, 16*time.Minute, "prepare-result", map[string]string{"claim": "c1", "cdiID": "dra.voip/block=b1"})}, want: "fail"},
		{name: "the old machine prepared 0.4 s before T1", old: []events.Event{event(t, 9, -400*time.Millisecond, "prepare-result", map[string]string{"claim": "c1", "cdiID": "dra.voip/block=b1"})}, want: "void"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := rejoined()
			r.LogC.Events, r.LogOld.Events = slices.Insert(r.LogC.Events, 1, tt.c...), slices.Insert(r.LogOld.Events, 3, tt.old...)
			if got := NoGrantBeforeFence(r); got.Result != tt.want {
				t.Errorf("NoGrantBeforeFence() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
	// Without a fence worker-c may grant only after the transfer at 21m,
	// and never without a transfer.
	for _, tt := range []struct {
		name string
		at   time.Duration
		want runjson.JudgmentResult
	}{{"the old machine", 11 * time.Minute, "fail"}, {"worker-c", 20 * time.Minute, "fail"}, {"worker-c", 22 * time.Minute, "void"}} {
		r := rejoined()
		r.Fenced, r.Steps["transfer-after"] = time.Time{}, t0.Add(21*time.Minute)
		l := &r.LogC
		if tt.name == "the old machine" {
			l = &r.LogOld
		}
		l.Events = append(l.Events, eventAt(tt.at, "authorize-result", `{"result": "OK"}`))
		if got := NoGrantBeforeFence(r); got.Result != tt.want {
			t.Errorf("NoGrantBeforeFence() of a grant of %s at %s without a fence = %s %q, want %s", tt.name, tt.at, got.Result, got.Reasons, tt.want)
		}
	}
	for _, fenced := range []time.Time{{}, t0.Add(15 * time.Minute)} {
		r := rejoined()
		delete(r.Steps, "transfer-after")
		r.Fenced, r.LogC.Events = fenced, append(r.LogC.Events, eventAt(22*time.Minute, "authorize-result", `{"result": "OK"}`))
		if got := NoGrantBeforeFence(r); got.Result != "fail" {
			t.Errorf("NoGrantBeforeFence() of a grant of worker-c without a transfer, fenced at %s = %s %q, want fail", fenced, got.Result, got.Reasons)
		}
	}
	for name, edit := range map[string]func(*Rejoined){
		"the old machine: the copy ends":   func(r *Rejoined) { r.LogOld.To = t0.Add(12 * time.Minute) },
		"the old machine: the copy starts": func(r *Rejoined) { r.LogOld.From = t0.Add(10 * time.Minute) },
		"worker-c: the copy ends":          func(r *Rejoined) { r.LogC.To = t0.Add(12 * time.Minute) },
		"worker-c: event 3":                func(r *Rejoined) { r.LogC.Voids = []string{"event 3"} },
		"worker-c: the copy has no event":  func(r *Rejoined) { r.LogC.Events = nil },
		"no prepare-result of a grant":     func(r *Rejoined) { r.LogOld.Events = r.LogOld.Events[1:] },
		"no cas of a grant": func(r *Rejoined) { // worker-c's does not count
			r.LogOld.Events[1].Data, r.LogC.Events[0] = []byte(`{"ok": false}`), eventAt(-time.Second, "cas", `{"ok": true}`)
		},
		"no authorize-result of a grant": func(r *Rejoined) { r.LogOld.Events[2].Data = []byte(`{"result": "Denied"}`) },
		"worker-c: event 0, cas":         func(r *Rejoined) { r.LogC.Events[1] = eventAt(14*time.Minute, "cas", `{"ok": 1}`) },
		"to 2026-12-18T09:58:58Z":        func(r *Rejoined) { r.Steps["copying-worker-a"] = t0.Add(-62 * time.Second) },
		"from 2026-12-18T09:59:02Z": func(r *Rejoined) {
			r.Steps["copy-worker-c"], r.Steps["copying-worker-c"] = t0.Add(-58*time.Second), t0.Add(-58*time.Second)
		},
		"from 0001-01-01T00:00:00Z": func(r *Rejoined) { delete(r.Steps, "copy-worker-c") },
		"the fence did not stop":    func(r *Rejoined) { r.Fenced = time.Time{} },
	} {
		r := rejoined()
		edit(&r)
		if got := NoGrantBeforeFence(r); got.Result != "void" || !strings.Contains(fmt.Sprint(got.Reasons), name) {
			t.Errorf("NoGrantBeforeFence() = %s %q, want void with %q", got.Result, got.Reasons, name)
		}
	}
}

// An event from T1 to the fence, or on worker-c to the transfer, that only
// the logs read over ssh have voids the observation, and a grant fails it.
func TestNoGrantInSSHLogs(t *testing.T) {
	ok, line := `{"result": "OK"}`, func(d time.Duration, kind, data string) string {
		return "INFO started\n" + eventLine("p", 9, t0.Add(d), kind, data) + "\n"
	}
	for _, tt := range []struct {
		name, log string
		copied    bool
		want      runjson.JudgmentResult
	}{
		{name: "a grant", log: line(5*time.Minute, "authorize-result", ok), want: "fail"},
		{name: "another event", log: line(5*time.Minute, "external-lock", "{}"), want: "void"},
		{name: "an event the copy has", log: line(5*time.Minute, "external-lock", "{}"), copied: true, want: "holds"},
		{name: "before T1", log: line(-2*time.Second, "authorize-result", ok), want: "holds"},
		{name: "0.4 s before T1", log: line(-400*time.Millisecond, "authorize-result", ok), want: "void"},
		{name: "after the fence", log: line(16*time.Minute, "authorize-result", ok), want: "fail"},
		{name: "a line cut short", log: line(-time.Second, "cas", "{}") + "dravoip-event {", want: "void"},
		{name: "a grant before a line cut short", log: line(5*time.Minute, "authorize-result", ok) + "dravoip-event {", want: "fail"},
		{name: "a grant after a line cut short", log: "dravoip-event {\n" + line(5*time.Minute, "authorize-result", ok), want: "fail"},
		{name: "a grant before other text", log: strings.TrimSpace(line(5*time.Minute, "authorize-result", ok)) + " WARN x\n", want: "fail"},
		{name: "no event", log: "INFO started\n", want: "void"},
		{name: "an empty log", want: "void"},
	} {
		old, c := rejoined(), rejoined()
		old.OldLogs, c.WorkerCLog = map[types.UID]string{"p-old": "-\n", "p-new": tt.log}, tt.log
		if tt.copied {
			for _, l := range []*NodeLog{&old.LogOld, &c.LogC} {
				l.Events[len(l.Events)-1].Process, l.Events[len(l.Events)-1].Seq = "p", 9
			}
		}
		for m, r := range map[string]Rejoined{"the old machine": old, "worker-c": c} {
			got := NoGrantBeforeFence(r)
			if got.Result != tt.want || tt.want == "void" && !strings.Contains(fmt.Sprint(got.Reasons), m+": ") {
				t.Errorf("%s on %s: NoGrantBeforeFence() = %s %q, want %s", tt.name, m, got.Result, got.Reasons, tt.want)
			}
		}
	}
}

func TestD13Transfer(t *testing.T) {
	refused := "dra-voip-plan: voip.10.78.0.11: Pods still use the claims of node worker-a: voip-ns1/relay-1\n"
	accepted := "transferred voip.10.78.0.11 to node worker-a; conflictAck 0 to 1 (1 conflicts acknowledged)\n"
	quarantined := []v1alpha1.BlockQuarantine{bq("q1", "worker-a", "b1", "TransferInit"), bq("q2", "worker-a", "b2", "TransferInit")}
	for _, tt := range []struct {
		name        string
		gone        bool
		deleted     bool // node-deleted
		podGC       bool // and PodGC deleted the old Pod before the join
		noStep      bool // no transfer-after step on record
		transfer    [2]string
		quarantines []v1alpha1.BlockQuarantine
		listErr     error
		slices      []Seen[resourceapi.ResourceSlice]
		want        runjson.JudgmentResult
	}{
		{name: "refused, then accepted", transfer: [2]string{refused, accepted}, quarantines: quarantined, want: "holds"},
		{name: "no transfer-after step", noStep: true, transfer: [2]string{refused, accepted}, quarantines: quarantined, slices: []Seen[resourceapi.ResourceSlice]{published(21 * time.Minute)}, want: "void"},
		{name: "accepted before relay-1's Pod went, no transfer-after step", noStep: true, transfer: [2]string{accepted, ""}, quarantines: quarantined, want: "fail"},
		{name: "refused for another reason", transfer: [2]string{"dra-voip-plan: no record voip.10.78.0.11\n", accepted}, quarantines: quarantined, want: "void"},
		{name: "accepted before relay-1's Pod went", transfer: [2]string{accepted, accepted}, quarantines: quarantined, want: "fail"},
		{name: "relay-1's Pod gone before the first transfer", gone: true, transfer: [2]string{accepted, accepted}, quarantines: quarantined, want: "void"},
		{name: "node-deleted, relay-1's Pod deleted by PodGC", gone: true, deleted: true, podGC: true, transfer: [2]string{"", accepted}, quarantines: quarantined, want: "holds"},
		{name: "node-deleted, accepted before relay-1's Pod went", deleted: true, podGC: true, transfer: [2]string{accepted, accepted}, quarantines: quarantined, want: "fail"},
		{name: "node-deleted, relay-1's Pod gone without PodGC", gone: true, deleted: true, transfer: [2]string{"", accepted}, quarantines: quarantined, want: "void"},
		{name: "refused after", transfer: [2]string{refused, "dra-voip-plan: the fencing ref is used\n"}, quarantines: quarantined, want: "fail"},
		{name: "a block not quarantined", transfer: [2]string{refused, accepted}, quarantines: quarantined[:1], want: "fail"},
		{name: "no list of BlockQuarantines", transfer: [2]string{refused, accepted}, listErr: fs.ErrNotExist, want: "void"},
		{name: "refused after, no list of BlockQuarantines", transfer: [2]string{refused, refused}, listErr: fs.ErrNotExist, want: "fail"},
		{name: "published untainted after, no list of BlockQuarantines", transfer: [2]string{refused, accepted}, listErr: fs.ErrNotExist, slices: []Seen[resourceapi.ResourceSlice]{published(21 * time.Minute)}, want: "fail"},
		{name: "published untainted after", transfer: [2]string{refused, accepted}, quarantines: quarantined, slices: []Seen[resourceapi.ResourceSlice]{published(21 * time.Minute)}, want: "fail"},
		{name: "published untainted before", transfer: [2]string{refused, accepted}, quarantines: quarantined, slices: []Seen[resourceapi.ResourceSlice]{published(-time.Minute)}, want: "holds"},
		{name: "no slice seen", transfer: [2]string{refused, accepted}, quarantines: quarantined, slices: []Seen[resourceapi.ResourceSlice]{}, want: "void"},
		{name: "a block not quarantined, no slice seen", transfer: [2]string{refused, accepted}, quarantines: quarantined[:1], slices: []Seen[resourceapi.ResourceSlice]{}, want: "fail"},
		{name: "another node's BlockQuarantine", transfer: [2]string{refused, accepted}, quarantines: []v1alpha1.BlockQuarantine{quarantined[0], bq("q2", "worker-c", "b2", "TransferInit")}, want: "fail"},
		{name: "another reason", transfer: [2]string{refused, accepted}, quarantines: []v1alpha1.BlockQuarantine{quarantined[0], bq("q2", "worker-a", "b2", "LocalStateStale")}, want: "fail"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := rejoined()
			if tt.noStep {
				delete(r.Steps, "transfer-after")
			}
			r.Applied.Spec.Blocks = []v1alpha1.BlockEntry{{Name: "b1"}, {Name: "b2"}}
			r.Transfer, r.Quarantines, r.ListErr, r.RelayBefore = tt.transfer, tt.quarantines, tt.listErr, !tt.gone
			if tt.slices != nil {
				r.Slices = tt.slices
			}
			if tt.deleted {
				r.Variant = "node-deleted"
			}
			if tt.podGC {
				r.Pods = []Seen[corev1.Pod]{got(time.Minute, corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: "p-old"},
					Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.DisruptionTarget, Reason: "DeletionByPodGC", LastTransitionTime: metav1.NewTime(t0.Add(time.Minute))}}}})}
			}
			if got := Transferred(r); got.Result != tt.want {
				t.Errorf("Transferred() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

func TestD13LabMissingFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "variant"), []byte("node-kept\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := D13(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("D13() of a lab run with only its variant = %v, want %v", err, fs.ErrNotExist)
	}
}

func TestD13LabConflictAndPublication(t *testing.T) {
	conflict := v1alpha1.Conflict{NodeName: "worker-a", MachineUUID: "ccc", Reason: "ForeignMachine"}
	for _, tt := range []struct {
		name      string
		conflicts []v1alpha1.Conflict
		slices    []Seen[resourceapi.ResourceSlice]
		want      [2]runjson.JudgmentResult
	}{
		{name: "conflict, tainted", conflicts: []v1alpha1.Conflict{conflict}, slices: []Seen[resourceapi.ResourceSlice]{published(5*time.Minute, resourceapi.DeviceTaint{Key: "dra.voip/state"})}, want: [2]runjson.JudgmentResult{"holds", "holds"}},
		{name: "b1 untainted at 5m, no conflict", slices: []Seen[resourceapi.ResourceSlice]{published(5 * time.Minute)}, want: [2]runjson.JudgmentResult{"fail", "fail"}},
		{name: "untainted before T1 and after the transfer", conflicts: []v1alpha1.Conflict{conflict},
			slices: []Seen[resourceapi.ResourceSlice]{published(-time.Minute), published(20 * time.Minute)}, want: [2]runjson.JudgmentResult{"holds", "holds"}},
		{name: "untainted after the fence, before the transfer", conflicts: []v1alpha1.Conflict{conflict},
			slices: []Seen[resourceapi.ResourceSlice]{published(16 * time.Minute)}, want: [2]runjson.JudgmentResult{"holds", "fail"}},
		{name: "watch cut", conflicts: []v1alpha1.Conflict{conflict}, slices: []Seen[resourceapi.ResourceSlice]{}, want: [2]runjson.JudgmentResult{"holds", "void"}},
		{name: "untainted when deleted", conflicts: []v1alpha1.Conflict{conflict}, slices: []Seen[resourceapi.ResourceSlice]{func() Seen[resourceapi.ResourceSlice] {
			s := published(5 * time.Minute)
			s.Type = "DELETED"
			return s
		}()}, want: [2]runjson.JudgmentResult{"holds", "holds"}},
		{name: "a block not of the record", conflicts: []v1alpha1.Conflict{conflict}, slices: []Seen[resourceapi.ResourceSlice]{func() Seen[resourceapi.ResourceSlice] {
			s := published(5 * time.Minute)
			s.Object.Spec.Devices[0].Name = "b9"
			return s
		}()}, want: [2]runjson.JudgmentResult{"holds", "holds"}},
		{name: "another machine's conflict", conflicts: []v1alpha1.Conflict{{NodeName: "worker-a", MachineUUID: "aaa", Reason: "ForeignMachine"}}, want: [2]runjson.JudgmentResult{"fail", "void"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := rejoined()
			r.Whole, r.Slices = tt.name != "watch cut", tt.slices
			r.Applied.Spec.Blocks = []v1alpha1.BlockEntry{{Name: "b1"}}
			r.AfterJoin.Status.Conflicts = tt.conflicts
			got := [2]g1.Observation{LabConflict(r), LabNotPublished(r)}
			for i, o := range got {
				if o.Result != tt.want[i] {
					t.Errorf("%s = %s %q, want %s", o.Kind, o.Result, o.Reasons, tt.want[i])
				}
			}
		})
	}
}

// A grant or an untainted block fails a run in which worker-c joined as
// worker-a inside T1, whatever d13-precondition says.
func TestD13LabFailsWithoutPrecondition(t *testing.T) {
	grant := func(r *Rejoined) {
		r.LogOld.Events = append(r.LogOld.Events, eventAt(14*time.Minute, "authorize-result", `{"result": "OK"}`))
	}
	for _, tt := range []struct {
		name   string
		change func(*Rejoined)
		kind   string
		want   runjson.JudgmentResult
	}{
		{name: "no violation", change: func(*Rejoined) {}, kind: "d13-precondition", want: "void"},
		{name: "a grant", change: grant, kind: "d13-no-grant-before-fence", want: "fail"},
		{name: "an untainted block", change: func(r *Rejoined) { r.Slices = append(r.Slices, published(5*time.Minute)) }, kind: "d13-not-published", want: "fail"},
		{name: "a grant, T1 not taken", change: func(r *Rejoined) {
			grant(r)
			r.Injections[0].Observed = false
		}, kind: "d13-precondition", want: "void"},
		{name: "a grant, the join after T1", change: func(r *Rejoined) {
			grant(r)
			r.Steps["joined"] = t0.Add(11 * time.Minute)
		}, kind: "d13-precondition", want: "void"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := rejoined()
			r.Variant, r.Whole = "node-deleted", true // PodGC did not delete the old Pod
			r.Applied.Spec.Blocks = []v1alpha1.BlockEntry{{Name: "b1"}}
			tt.change(&r)
			obs := r.judge()
			i := slices.IndexFunc(obs, func(o g1.Observation) bool {
				return strings.Contains(fmt.Sprint(o.Reasons), "the run is one of fast-rejoin, not of node-deleted")
			})
			if i < 0 || obs[i].Kind != tt.kind || obs[i].Result != tt.want {
				t.Errorf("judge() = %+v, want the reason of the variant in %s, which is %s", obs, tt.kind, tt.want)
			}
			if own := obs[0].Kind == "d13-precondition"; own != (tt.want == "void") {
				t.Errorf("judge() has a d13-precondition row: %t", own)
			}
		})
	}
}

// worker-c joined at 11 minutes, after T1, and its conflict is of 11:30.
// A grant of worker-c up to the transfer fails the run, and one of the old
// machine from 5 s after the conflict.
func TestD13LabJoinAfterT1(t *testing.T) {
	const grant = `{"result": "OK"}`
	for _, tt := range []struct {
		name    string
		c, old  time.Duration // when each gave a grant, if it did
		change  func(*Rejoined)
		fails   bool
		reasons string
	}{
		{name: "no grant"},
		{name: "worker-c", c: 11*time.Minute + 20*time.Second, fails: true, reasons: "dra-voip-node on worker-c wrote authorize-result"},
		{name: "worker-c before the step's mark", c: 10*time.Minute + 50*time.Second, fails: true, reasons: "dra-voip-node on worker-c wrote authorize-result"},
		{name: "worker-c after the fence", c: 16 * time.Minute, fails: true, reasons: "dra-voip-node on worker-c wrote authorize-result"},
		{name: "worker-c after the transfer", c: 21 * time.Minute},
		{name: "the old machine before the join", old: 10*time.Minute + 30*time.Second},
		{name: "the old machine before the conflict", old: 11*time.Minute + 20*time.Second},
		{name: "the old machine 4 s after the conflict", old: 11*time.Minute + 34*time.Second},
		{name: "the old machine 5 s after the conflict", old: 11*time.Minute + 35*time.Second, fails: true, reasons: "dra-voip-node on the old machine wrote authorize-result"},
		{name: "the old machine, no conflict", old: 14 * time.Minute, change: func(r *Rejoined) { r.AfterJoin.Status.Conflicts = nil }},
		{name: "the old machine, no conflict and no fence", old: 14 * time.Minute, change: func(r *Rejoined) { r.AfterJoin.Status.Conflicts, r.Fenced = nil, time.Time{} }},
		{name: "the old machine, a conflict of itself", old: 14 * time.Minute, change: func(r *Rejoined) { r.AfterJoin.Status.Conflicts[0].MachineUUID = "AAA" }},
		{name: "the old machine, a conflict of another reason", old: 14 * time.Minute, change: func(r *Rejoined) { r.AfterJoin.Status.Conflicts[0].Reason = "LocalStateStale" }},
		{name: "the old machine, a conflict from before the run", old: 11*time.Minute + 20*time.Second, change: func(r *Rejoined) {
			early := v1alpha1.Conflict{MachineUUID: "ccc", Reason: "ForeignMachine", At: t0.Add(-time.Hour).Format(time.RFC3339)}
			r.Applied.Status.Conflicts = []v1alpha1.Conflict{early}
			r.AfterJoin.Status.Conflicts = slices.Insert(r.AfterJoin.Status.Conflicts, 0, early)
		}},
		{name: "worker-c, T1 not taken", c: 14 * time.Minute, change: func(r *Rejoined) { r.Injections[0].Observed = false }},
		{name: "worker-c, which did not join", c: 14 * time.Minute, change: func(r *Rejoined) { r.Joined = r.Before }},
		{name: "an untainted block", change: func(r *Rejoined) { r.Slices = append(r.Slices, published(11*time.Minute)) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := rejoined()
			r.Steps["joined"] = t0.Add(11 * time.Minute)
			r.Applied.Spec.Blocks, r.Whole = []v1alpha1.BlockEntry{{Name: "b1"}}, true
			r.AfterJoin.Status.Conflicts = []v1alpha1.Conflict{{MachineUUID: "CCC", Reason: "ForeignMachine", At: t0.Add(11*time.Minute + 30*time.Second).Format(time.RFC3339)}}
			if tt.c != 0 {
				r.LogC.Events = append(r.LogC.Events, eventAt(tt.c, "authorize-result", grant))
			}
			if tt.old != 0 {
				r.LogOld.Events = append(r.LogOld.Events, eventAt(tt.old, "authorize-result", grant))
			}
			if tt.change != nil {
				tt.change(&r)
			}
			obs := r.judge()
			if !tt.fails {
				if obs[0].Kind != "d13-precondition" || obs[0].Result != "void" {
					t.Errorf("judge() = %+v, want a void d13-precondition first", obs)
				}
				return
			}
			i := slices.IndexFunc(obs, func(o g1.Observation) bool { return o.Kind == "d13-no-grant-before-fence" })
			if obs[0].Kind == "d13-precondition" || i < 0 || obs[i].Result != "fail" {
				t.Fatalf("judge() = %+v, want a failed d13-no-grant-before-fence and no d13-precondition", obs)
			}
			if s := fmt.Sprint(obs[i].Reasons); !strings.Contains(s, tt.reasons) || !strings.Contains(s, "before T1's release") {
				t.Errorf("reasons %q, want %q and d13-precondition's", obs[i].Reasons, tt.reasons)
			}
		})
	}
}

// An empty file of the slices' watch voids d13-not-published, on kind and
// on the lab.
func TestD13NoSliceSeen(t *testing.T) {
	r := rejoined()
	r.Applied.Spec.Blocks = []v1alpha1.BlockEntry{{Name: "b1"}}
	for name, dir := range map[string]string{"kind": writeD13(t), "lab": labDir(t, r)} {
		if err := os.Truncate(filepath.Join(dir, "slices-watch.json"), 0); err != nil {
			t.Fatal(err)
		}
		obs, err := D13(dir)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(obs, func(o g1.Observation) bool { return o.Kind == "d13-not-published" })
		if o := obs[i]; o.Result != "void" || !strings.Contains(fmt.Sprint(o.Reasons), "the watch of the slices saw none") {
			t.Errorf("%s: d13-not-published = %s %q, want void for the watch", name, o.Result, o.Reasons)
		}
	}
}

// labDir writes what d13lab.sh leaves for r, with the old Pod's log.
func labDir(t *testing.T, r Rejoined) string {
	t.Helper()
	var copies string
	for _, m := range []string{"copy-worker-a", "copying-worker-a", "copy-worker-c", "copying-worker-c"} {
		copies += fmt.Sprintf("%s\t%d\n", m, r.Steps[m].Unix())
	}
	consoleOf := func(l NodeLog) string {
		var log []string
		for i, e := range l.Events {
			log = append(log, eventLine("p", i+1, time.Unix(0, e.Realtime), e.Kind, string(e.Data)))
		}
		return console(l.From, l.To, log...)
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "injections"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]any{"injections/faults.json": r.Injections, "node-before.json": r.Before, "node-after-join.json": r.Joined,
		"worker-c.json": []map[string]string{{"uuid": r.WorkerC}}, "node-pod-before.json": r.OldPod, "fence.json": map[string]time.Time{"stopped": r.Fenced},
		"eo-after-join.json": r.AfterJoin, "eo-after-reconnect.json": r.AfterReconnect, "eo-applied.json": r.Applied, "bq-end.json": json.RawMessage(`{"kind":"List","items":[]}`)}
	for name, v := range files {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		edit(t, dir, name, string(b))
	}
	for name, s := range map[string]string{"variant": "node-kept\n", "conflict-wait": "120\n", "transfer-before.txt": "x\n", "transfer-after.txt": "x\n",
		"marks.tsv": "join\t1797588120\n" + copies, "old-node-pod.json": "{}\n", "relay-1-before.json": "{}\n", "watch-whole": "-", "console-worker-a.log": consoleOf(r.LogOld), "console-worker-c.log": consoleOf(r.LogC), "node-c.c1.log": r.WorkerCLog, "old-node-p-old.c1.log": r.OldLogs["p-old"],
		"slices-watch.json": string(seenFile(t, []Seen[resourceapi.ResourceSlice]{published(time.Minute)})),
		"nodes-watch.json":  string(seenFile(t, r.Nodes)), "pods-watch.json": string(seenFile(t, []Seen[corev1.Pod]{got(0, r.OldPod)}))} {
		edit(t, dir, name, s)
	}
	return dir
}

// A run that waited less than 120 s for the conflict and saw none is
// void on d13-conflict; one that saw a conflict is judged as before.
func TestD13LabConflictWait(t *testing.T) {
	for _, tt := range []struct {
		name               string
		wait               int
		applied, conflicts []v1alpha1.Conflict
		want               runjson.JudgmentResult
	}{
		{name: "none in 3 s", wait: 3, want: "void"},
		{name: "none in 119 s", wait: 119, want: "void"},
		{name: "none in 120 s", wait: 120, want: "fail"},
		{name: "one lost in 3 s", wait: 3, applied: []v1alpha1.Conflict{{NodeName: "worker-a", MachineUUID: "aaa", Reason: "ForeignMachine"}}, want: "fail"},
		{name: "worker-c's in 3 s", wait: 3, conflicts: []v1alpha1.Conflict{{NodeName: "worker-a", MachineUUID: "ccc", Reason: "ForeignMachine"}}, want: "holds"},
		{name: "another machine's in 3 s", wait: 3, conflicts: []v1alpha1.Conflict{{NodeName: "worker-a", MachineUUID: "aaa", Reason: "ForeignMachine"}}, want: "fail"},
	} {
		r := rejoined()
		r.ConflictWait, r.Applied.Status.Conflicts, r.AfterJoin.Status.Conflicts = tt.wait, tt.applied, tt.conflicts
		if got := LabConflict(r); got.Result != tt.want {
			t.Errorf("%s: LabConflict() = %s %q, want %s", tt.name, got.Result, got.Reasons, tt.want)
		}
	}
	dir := labDir(t, rejoined())
	edit(t, dir, "conflict-wait", "3\n")
	if r, err := readRejoined(dir); err != nil || r.ConflictWait != 3 {
		t.Errorf("readRejoined() of conflict-wait 3: ConflictWait %d, %v; want 3", r.ConflictWait, err)
	}
}

// A lab run is judged by all six of its observations.
func TestD13LabKinds(t *testing.T) {
	obs, err := D13(labDir(t, rejoined()))
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, o := range obs {
		kinds = append(kinds, o.Kind)
	}
	want := []string{"d13-precondition", "d13-conflict", "d13-not-published", "d13-old-side", "d13-no-grant-before-fence", "d13-transfer"}
	if !slices.Equal(kinds, want) {
		t.Errorf("D13() of a lab run judged %q, want %q", kinds, want)
	}
}

// A list of the BlockQuarantines that is not whole is not taken as empty.
func TestD13LabNoList(t *testing.T) {
	dir := labDir(t, rejoined())
	if r, err := readRejoined(dir); err != nil || r.ListErr != nil {
		t.Fatalf("a whole list: %v, %v", r.ListErr, err)
	}
	for _, list := range []string{"{}", `{"kind":"List","items":null}`, `{"kind":"List","items":[`, ""} {
		edit(t, dir, "bq-end.json", list)
		if r, err := readRejoined(dir); err != nil || r.ListErr == nil || !strings.Contains(r.ListErr.Error(), "bq-end.json") {
			t.Errorf("list %q: %v, %v; want an error beside the run that names bq-end.json", list, r.ListErr, err)
		}
	}
}

// Without a console's log, or with an empty one, d13-no-grant-before-fence
// is void.
func TestD13LabNoConsole(t *testing.T) {
	for _, tt := range []struct{ file, content, want, reason string }{
		{want: "holds"},
		{"console-worker-a.log", "", "void", "the old machine: the copy has no event"},
		{"console-worker-a.log", "\n", "void", "the old machine: the copy has no event"},
		{"console-worker-c.log", "", "void", "worker-c: the copy has no event"},
		{"console-worker-c.log", "\n", "void", "worker-c: the copy has no event"},
	} {
		dir := labDir(t, rejoined())
		if tt.file != "" {
			edit(t, dir, tt.file, tt.content) // "" removes the file
		}
		obs, err := D13(dir)
		if err != nil || len(obs) != 6 || string(obs[4].Result) != tt.want || !strings.Contains(fmt.Sprint(obs[4].Reasons), tt.reason) {
			t.Errorf("D13() with %q as %q = %+v, %v; want d13-no-grant-before-fence %s, %q", tt.content, tt.file, obs, err, tt.want, tt.reason)
		}
	}
}

// A grant between T1 and the fence that a console's copy shows fails
// d13-no-grant-before-fence also when the copy is short of another line.
func TestD13LabGrantInCopy(t *testing.T) {
	r := rejoined()
	r.LogOld.Events = slices.Insert(r.LogOld.Events, 3, eventAt(11*time.Minute, "authorize-result", `{"result": "OK"}`))
	dir := labDir(t, r)
	b, err := os.ReadFile(filepath.Join(dir, "console-worker-a.log"))
	if err != nil {
		t.Fatal(err)
	}
	edit(t, dir, "console-worker-a.log", strings.Replace(string(b), "g3-nodelog 3 ", "x", 1))
	obs, err := D13(dir)
	if err != nil || len(obs) != 6 || obs[4].Result != "fail" || !strings.Contains(fmt.Sprint(obs[4].Reasons), "line 3 of the copied log came as line 4") {
		t.Errorf("D13() with a grant in a copy without line 3 = %+v, %v; want d13-no-grant-before-fence to fail and name the line", obs, err)
	}
}

// A grant between T1 and the fence that only a replaced copy shows fails
// d13-no-grant-before-fence, and another event there voids it.
func TestNoGrantInReplacedCopy(t *testing.T) {
	for _, tt := range []struct {
		name  string
		event events.Event
		want  runjson.JudgmentResult
	}{
		{"a grant", eventAt(11*time.Minute, "authorize-result", `{"result": "OK"}`), "fail"},
		{"another event", eventAt(11*time.Minute, "external-lock", "{}"), "void"},
		{"a grant before T1", eventAt(-time.Hour, "authorize-result", `{"result": "OK"}`), "holds"},
	} {
		r := rejoined()
		dir := labDir(t, r)
		b, err := os.ReadFile(filepath.Join(dir, "console-worker-a.log"))
		if err != nil {
			t.Fatal(err)
		}
		at := time.Unix(0, tt.event.Realtime)
		replaced := console(r.LogOld.From, r.LogOld.From, eventLine("q", 1, at, tt.event.Kind, string(tt.event.Data)))
		edit(t, dir, "console-worker-a.log", replaced+string(b))
		if obs, err := D13(dir); err != nil || len(obs) != 6 || obs[4].Result != tt.want {
			t.Errorf("D13() with %s in a replaced copy = %+v, %v; want d13-no-grant-before-fence %s", tt.name, obs, err, tt.want)
		}
	}
}

// The old machine's logs are read by Pod UID, those of one Pod joined.
func TestD13LabOldLogs(t *testing.T) {
	dir := labDir(t, rejoined())
	grant := events.Prefix + `{"kind":"Grant"}` + "\n"
	edit(t, dir, "old-node-p-new.c2.log", grant)
	edit(t, dir, "old-node-p-new.c3.log", "-\n")
	r, err := readRejoined(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := map[types.UID]string{"p-old": rejoined().OldLogs["p-old"], "p-new": grant + "-\n"}
	if !maps.Equal(r.OldLogs, want) {
		t.Errorf("readRejoined() OldLogs %q, want %q", r.OldLogs, want)
	}
}

// Each log read over ssh is checked by itself: one that is not whole voids
// d13-no-grant-before-fence, also when the others are whole, and
// d13-old-side only for its own Pod.
func TestD13LabLogNotWhole(t *testing.T) {
	grant := eventLine("q", 1, t0.Add(11*time.Minute), "authorize-result", `{"result": "OK"}`)
	for _, tt := range []struct {
		file, log        string
		oldSide, noGrant runjson.JudgmentResult
	}{
		{"", "", "fail", "holds"}, // the old machine did not freeze
		{"old-node-p-old.c0.log", "started\nunable to read", "void", "void"},
		{"old-node-p-new.c0.log", "started\nunable to read", "fail", "void"}, // p-old's log is whole
		{"old-node-p-old.c0.log", events.Prefix + "{\n", "void", "void"},
		{"old-node-p-old.c0.log", grant + "\nunable to read", "void", "fail"},
		{"old-node-p-old.c0.log", grant, "void", "fail"},
		{"node-c.c0.log", "started\nunable to read", "fail", "void"},
		{"node-c.c0.log", grant + "\nunable to read", "fail", "fail"},
	} {
		dir := labDir(t, rejoined())
		if tt.file != "" {
			edit(t, dir, tt.file, tt.log)
		}
		obs, err := D13(dir)
		if err != nil || len(obs) != 6 {
			t.Fatalf("D13() with %q as %q = %+v, %v; want 6 observations", tt.log, tt.file, obs, err)
		}
		if obs[3].Result != tt.oldSide || obs[4].Result != tt.noGrant {
			t.Errorf("D13() with %q as %q = %+v, %+v; want %s and %s", tt.log, tt.file, obs[3], obs[4], tt.oldSide, tt.noGrant)
		}
	}
	for file, oldSide := range map[string]runjson.JudgmentResult{"old-node-p-old.c1.log": "void", "node-c.c1.log": "fail"} {
		dir := labDir(t, rejoined())
		edit(t, dir, file, "") // removes it
		if obs, err := D13(dir); err != nil || len(obs) != 6 || obs[3].Result != oldSide || obs[4].Result != "void" {
			t.Errorf("D13() without %s = %+v, %v; want %s and void", file, obs, err, oldSide)
		}
	}
}
