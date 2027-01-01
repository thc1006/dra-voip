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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

func bq(name, node, block, reason string) v1alpha1.BlockQuarantine {
	return v1alpha1.BlockQuarantine{ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1alpha1.BlockQuarantineSpec{Node: node, Block: block, Reason: reason}}
}

func TestStaleReason(t *testing.T) {
	old, other := bq("q0", "w", "b1", "ForeignSocket"), bq("q1", "w", "b1", "LocalStateUntrusted")
	unread := errors.New("not read")
	type list = []v1alpha1.BlockQuarantine
	tests := []struct {
		name   string
		blocks []string
		lists  QuarantineLists
		want   runjson.JudgmentResult
		wrong  int
	}{
		{name: "row 13", blocks: []string{"b1", "b2"}, lists: QuarantineLists{After: list{bq("q1", "w", "b1", "LocalStateStale"), bq("q2", "w", "b2", "LocalStateStale")}}, want: "holds"},
		{name: "row 10 after an old one", blocks: []string{"b1"}, lists: QuarantineLists{Before: list{old}, After: list{old, bq("q1", "w", "b1", "DuplicateIdentity")}}, want: "holds"},
		{name: "another reason", blocks: []string{"b1"}, lists: QuarantineLists{After: list{other}}, want: "fail", wrong: 1},
		{name: "only the old one", blocks: []string{"b1"}, lists: QuarantineLists{Before: list{old}, After: list{old}}, want: "fail"},
		{name: "another node", blocks: []string{"b1"}, lists: QuarantineLists{After: list{bq("q1", "w2", "b1", "LocalStateStale")}}, want: "fail"},
		{name: "no blocks", want: "void"},
		{name: "before not read", blocks: []string{"b1"}, lists: QuarantineLists{After: list{bq("q1", "w", "b1", "LocalStateStale")}, NoBefore: unread}, want: "void"},
		{name: "before not read, another reason", blocks: []string{"b1"}, lists: QuarantineLists{After: list{other}, NoBefore: unread}, want: "void"},
		{name: "before not read, none after", blocks: []string{"b1"}, lists: QuarantineLists{NoBefore: unread}, want: "fail"},
		{name: "after not read", blocks: []string{"b1"}, lists: QuarantineLists{NoAfter: unread}, want: "void"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, wrong := StaleReason("w", tt.blocks, tt.lists)
			if got.Result != tt.want || len(wrong) != tt.wrong {
				t.Errorf("StaleReason() = %s %q and %q, want %s and %d for another reason", got.Result, got.Reasons, wrong, tt.want, tt.wrong)
			}
		})
	}
}

// writeD14 writes the files of a run of d14.sh in which relay-1 got the
// worker's block after the copy and the node quarantined it for row 13.
func writeD14(t *testing.T, epochs string) string {
	t.Helper()
	dir := t.TempDir()
	eo := func(gen int) string {
		return fmt.Sprintf(`{"spec":{"owners":[{"nodeName":"w"}],"blocks":[{"name":"b1"}]},"status":{"generation":%d,"txnID":"t%[1]d"}}`, gen)
	}
	files := map[string]string{
		"eo-copy.json": eo(1), "eo-granted.json": eo(3), "eo-after.json": eo(3),
		"relayepochs-copy.json":        `{"kind":"List","items":[` + epochs + `]}`,
		"blockquarantines-before.json": `{"kind":"List","items":[]}`,
		"blockquarantines-after.json":  `{"kind":"List","items":[{"metadata":{"name":"q1"},"spec":{"node":"w","block":"b1","reason":"LocalStateStale"}}]}`,
		"relay-1-after.json":           `{"status":{"phase":"Failed","containerStatuses":[{"name":"relay","state":{"terminated":{"exitCode":137}}}]}}`,
		"node-after.log":               `dravoip-event {"seq":1,"kind":"block-state","data":{"block":"b1","from":"Starting","to":"Quarantined"}}` + "\n",
		"slices-watch.json": `{"type":"ADDED","object":{"metadata":{"name":"s"},"spec":{"devices":[{"name":"b1","taints":[{"key":"dra.voip/state","value":"Starting","effect":"NoSchedule"}]}]}}}` + "\n" +
			`{"type":"MODIFIED","object":{"metadata":{"name":"s"},"spec":{"devices":[{"name":"b1","taints":[{"key":"dra.voip/state","value":"Quarantined","effect":"NoSchedule"}]}]}}}`,
		"node-back": "", "watch-whole": "", "variant": "before-grant\n",
	}
	for name, s := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// edit writes s to dir's file name, or removes the file when s is "".
func edit(t *testing.T, dir, name, s string) {
	t.Helper()
	var err error
	if s == "" {
		err = os.Remove(filepath.Join(dir, name))
	} else {
		err = os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// oomKilled has the OOM killer end relay-1 at time at, and its block
// Quarantined at 05:00:00.
func oomKilled(at string) func(*testing.T, string) {
	quarantined := time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC).UnixNano()
	return func(t *testing.T, dir string) {
		edit(t, dir, "relay-1-after.json", `{"status":{"phase":"Failed","containerStatuses":[{"name":"relay","state":{"terminated":{"exitCode":137,"reason":"OOMKilled","finishedAt":"`+at+`"}}}]}}`)
		edit(t, dir, "node-after.log", fmt.Sprintf(`dravoip-event {"seq":1,"realtime":%d,"kind":"block-state","data":{"block":"b1","from":"Starting","to":"Quarantined"}}`+"\n", quarantined))
	}
}

func TestD14(t *testing.T) {
	type test struct {
		name   string
		epochs string
		edit   func(t *testing.T, dir string)
		want   []runjson.JudgmentResult
	}
	tests := []test{
		{name: "stale state quarantined", want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds"}},
		{name: "copy after the grant", epochs: `{"metadata":{"name":"e1"}}`, want: []runjson.JudgmentResult{"void", "holds", "holds", "holds"}},
		{name: "generation did not move on", edit: func(t *testing.T, dir string) {
			edit(t, dir, "eo-copy.json", `{"spec":{"owners":[{"nodeName":"w"}],"blocks":[{"name":"b1"}]},"status":{"generation":3}}`)
		}, want: []runjson.JudgmentResult{"void", "holds", "holds", "holds"}},
		{name: "dra-voip-node not back", edit: func(t *testing.T, dir string) { edit(t, dir, "node-back", "") },
			want: []runjson.JudgmentResult{"void", "holds", "holds", "holds"}},
		{name: "relay-1 still running", edit: func(t *testing.T, dir string) { edit(t, dir, "relay-1-after.json", `{"status":{"phase":"Running"}}`) },
			want: []runjson.JudgmentResult{"holds", "fail", "holds", "holds"}},
		{name: "relay-1 failed without SIGKILL", edit: func(t *testing.T, dir string) {
			edit(t, dir, "relay-1-after.json", `{"status":{"phase":"Failed","containerStatuses":[{"name":"relay","state":{"terminated":{"exitCode":1}}}]}}`)
		}, want: []runjson.JudgmentResult{"holds", "fail", "holds", "holds"}},
		{name: "relay-1 ended by the OOM killer before the quarantine", edit: oomKilled("2026-12-10T04:59:59Z"),
			want: []runjson.JudgmentResult{"holds", "void", "holds", "holds"}},
		{name: "relay-1 ended by the OOM killer after the quarantine", edit: oomKilled("2026-12-10T05:00:01Z"),
			want: []runjson.JudgmentResult{"holds", "fail", "holds", "holds"}},
		{name: "slice watch cut", edit: func(t *testing.T, dir string) { edit(t, dir, "watch-whole", "") },
			want: []runjson.JudgmentResult{"holds", "void", "holds", "holds"}},
		{name: "relay-1 still running, no list after", edit: func(t *testing.T, dir string) {
			edit(t, dir, "relay-1-after.json", `{"status":{"phase":"Running"}}`)
			edit(t, dir, "blockquarantines-after.json", "{}")
		}, want: []runjson.JudgmentResult{"holds", "fail", "void", "holds"}},
	}
	// The list before or after without items, missing or cut.
	for how, list := range map[string]string{"without items": "{}", "null items": `{"kind":"List","items":null}`, "missing": "", "cut": `{"kind":"List","items":[`} {
		for _, r := range []struct {
			when, after string
			want        []runjson.JudgmentResult
		}{
			{"before", "", []runjson.JudgmentResult{"holds", "holds", "void", "holds"}},
			{"before", `{"kind":"List","items":[]}`, []runjson.JudgmentResult{"holds", "fail", "fail", "holds"}},
			{"after", "", []runjson.JudgmentResult{"holds", "void", "void", "holds"}},
		} {
			tests = append(tests, test{name: fmt.Sprintf("list %s %s, after %q", r.when, how, r.after), edit: func(t *testing.T, dir string) {
				if r.after != "" {
					edit(t, dir, "blockquarantines-after.json", r.after)
				}
				edit(t, dir, "blockquarantines-"+r.when+".json", list)
			}, want: r.want})
		}
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeD14(t, tt.epochs)
			if tt.edit != nil {
				tt.edit(t, dir)
			}
			obs, err := D14(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(obs) != len(tt.want) {
				t.Fatalf("D14() gave %d observations, want %d", len(obs), len(tt.want))
			}
			for i, o := range obs {
				if o.Result != tt.want[i] {
					t.Errorf("%s = %s %q, want %s", o.Kind, o.Result, o.Reasons, tt.want[i])
				}
			}
		})
	}
}

func TestD14MissingFile(t *testing.T) {
	dir := writeD14(t, "")
	edit(t, dir, "eo-after.json", "")
	if _, err := D14(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("D14() of a run without eo-after.json = %v, want %v", err, fs.ErrNotExist)
	}
}

// untainted is a slice event with block b1 published without a taint.
const untainted = `{"type":"ADDED","object":{"spec":{"devices":[{"name":"b1"}]}}}` + "\n"

// pausedCAS is dra-voip-node's log when the Prepare of claim c1 waits after
// its CAS.
const pausedCAS = `dravoip-event {"seq":1,"kind":"prepare","data":{"claims":["c1"]}}` + "\n" +
	`dravoip-event {"seq":2,"kind":"cas","data":{"kind":"Grant","ok":true}}` + "\n"

// writeLab writes the files of a lab run of variant over writeD14's: relay-1
// ran no container after the revert, voip-controller ran on worker-b and
// not on worker-a of the snapshot, and in a memory variant the paused
// Prepare hit its point, the memory snapshot was reverted, relay-2 was
// Ready before it, and a call went through one of the two relays from 100 s
// to 160 s, between the snapshot and the revert.
func writeLab(t *testing.T, variant string) string {
	t.Helper()
	dir := writeD14(t, "")
	edit(t, dir, "variant", variant+"\n")
	edit(t, dir, "relay-1-after.json", `{"status":{"phase":"Running"}}`)
	edit(t, dir, "relay-1-crictl.txt", "listed\n")
	edit(t, dir, "controller-node.txt", "worker-b\nlisted\n")
	edit(t, dir, "snapshot.json", `{"vm":"worker-a","name":"d14","op":"snapshot","state":"running"}`)
	if variant == "disk" {
		edit(t, dir, "boot-before.txt", "b1\n")
		edit(t, dir, "marks.tsv", "revert\t950.0\n")
		return dir
	}
	edit(t, dir, "fault-hits.log", memoryPoints[variant]+" pause\n")
	edit(t, dir, "snapshot.json", `{"vm":"worker-a","name":"d14","op":"snapshot","state":"running","ended":"1970-01-01T00:01:30Z"}`)
	edit(t, dir, "revert.json", `{"vm":"worker-a","name":"d14","op":"revert","state":"running","started":"1970-01-01T00:02:50Z"}`)
	labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "call", "run.json"): m07Run(t, 100, 160, nil)})
	edit(t, dir, "call-relayepochs.json", `{"items":[{"spec":{"claimUID":"c1","podUID":"p1"}},{"spec":{"claimUID":"c2","podUID":"p2"}}]}`)
	edit(t, dir, "relay-2.json", `{"metadata":{"uid":"p2"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}`)
	edit(t, dir, "relay-1-claim.json", `{"metadata":{"uid":"c1"}}`)
	edit(t, dir, "node-before-snapshot.log", `dravoip-event {"seq":1,"kind":"block-state","data":{"block":"b1","from":"Starting","to":"Quarantined"}}`+"\n")
	if variant == "memory-after-cas" {
		edit(t, dir, "node-before-snapshot.log", pausedCAS)
		edit(t, dir, "node-after.log", pausedCAS+`dravoip-event {"seq":3,"kind":"block-state","data":{"block":"b1","from":"Starting","to":"Quarantined"}}`+"\n")
	}
	return dir
}

// seenNode is a version of node w for nodes-watch.json, in boot.
func seenNode(boot string, ready corev1.ConditionStatus) string {
	return fmt.Sprintf(`{"type":"MODIFIED","object":{"metadata":{"name":"w"},"status":{"nodeInfo":{"bootID":%q},"conditions":[{"type":"Ready","status":%q}]}}}`+"\n", boot, ready)
}

// rebooted is what a watch sees of node w when a disk revert boots it again.
func rebooted() string {
	return seenNode("b1", corev1.ConditionTrue) + seenNode("b1", corev1.ConditionUnknown) + seenNode("b2", corev1.ConditionFalse) + seenNode("b2", corev1.ConditionTrue)
}

// writeNotBack writes the files of a run of variant whose dra-voip-node did
// not come back and quarantined nothing, with those of files over them.
func writeNotBack(t *testing.T, variant string, files map[string]string) string {
	t.Helper()
	dir, nodes := writeD14(t, ""), seenNode("b1", corev1.ConditionTrue)
	if variant == "disk" {
		dir, nodes = writeLab(t, "disk"), rebooted()
	}
	all := map[string]string{"node-back": "", "nodes-watch.json": nodes, "image-nodes.txt": "w\n", "nodes-whole": "-", "node-pods.json": `{"items":[{}]}`,
		"boot-before.txt": "b1\n", "marks.tsv": "revert\t950.0\nnode-ready\t1000.0\nwait-end\t1250.0\n", "blockquarantines-after.json": `{"kind":"List","items":[]}`}
	maps.Copy(all, files)
	for name, s := range all {
		if s != "" || name == "node-back" || name == "relay-1-crictl.txt" || name == "marks.tsv" || name == "node-after.log" {
			edit(t, dir, name, s)
		}
	}
	return dir
}

// A dra-voip-node that did not come back fails the run when everything
// was seen that it needs, and else voids it with what is missing.
func TestD14NotBack(t *testing.T) {
	const running = `{"items":[{"status":{"containerStatuses":[{"state":{"running":{"startedAt":"2026-12-25T10:00:00Z"}}}]}}]}`
	registered := func(boot string, second int, data string) string {
		return fmt.Sprintf(`dravoip-event {"seq":1,"kind":"register-result","bootID":%q,"realtime":%d000000000,"data":%s}`+"\n", boot, second, data)
	}
	unregistered := func(seqs ...int) (log string) {
		for _, seq := range seqs {
			log += fmt.Sprintf(`dravoip-event {"seq":%d,"process":"p1","kind":"lock","bootID":"b2","realtime":1100000000000,"data":{}}`+"\n", seq)
		}
		return log
	}
	for _, tt := range []struct {
		name, variant string
		files         map[string]string // "" removes the file
		void          string
	}{
		{name: "kind", variant: "before-grant"},
		{name: "kind, the Node not Ready", variant: "before-grant", files: map[string]string{"nodes-watch.json": rebooted()}, void: "the Node was not Ready at"},
		{name: "kind, no image", variant: "before-grant", files: map[string]string{"image-nodes.txt": "other\n"}, void: "its image was not seen"},
		{name: "kind, no Pod", variant: "before-grant", files: map[string]string{"node-pods.json": `{"items":[]}`}, void: "its Pod was not seen"},
		{name: "kind, runs", variant: "before-grant", files: map[string]string{"node-pods.json": running}, void: "did not see that its container started at 2026-12-25T10:00:00Z"},
		{name: "kind, the watch cut", variant: "before-grant", files: map[string]string{"nodes-whole": ""}, void: "did not run throughout"},
		{name: "kind, nothing recorded", variant: "before-grant", files: map[string]string{"image-nodes.txt": ""}, void: "nothing was seen of the Node"},
		{name: "disk", variant: "disk"},
		{name: "disk, 180 s from Ready", variant: "disk", files: map[string]string{"marks.tsv": "revert\t950.0\nnode-ready\t1000.0\nwait-end\t1180.0\n"}},
		{name: "disk, 179 s from Ready", variant: "disk", files: map[string]string{"marks.tsv": "revert\t950.0\nnode-ready\t1000.0\nwait-end\t1179.0\n"}, void: "the wait ended 2m59s after the Node was Ready again"},
		{name: "disk, Ready not marked", variant: "disk", files: map[string]string{"marks.tsv": "revert\t950.0\nwait-end\t1300.0\n"}, void: "was not marked"},
		{name: "disk, never booted again", variant: "disk", files: map[string]string{"nodes-watch.json": seenNode("b1", corev1.ConditionTrue)}, void: "not Ready in a boot after the revert"},
		{name: "disk, never Ready again", variant: "disk", files: map[string]string{"nodes-watch.json": seenNode("b1", corev1.ConditionTrue) + seenNode("b2", corev1.ConditionFalse)},
			void: "not Ready in a boot after the revert"},
		{name: "disk, not Ready for a while", variant: "disk", files: map[string]string{"nodes-watch.json": rebooted() + seenNode("b2", corev1.ConditionUnknown) + seenNode("b2", corev1.ConditionTrue)}, void: "the Node was not Ready at"},
		{name: "disk, no image", variant: "disk", files: map[string]string{"image-nodes.txt": "other\n"}, void: "its image was not seen"},
		{name: "disk, the wait's end not marked", variant: "disk", files: map[string]string{"marks.tsv": "revert\t950.0\nnode-ready\t1000.0\n"}, void: "was not marked"},
		{name: "disk, relay-1's containers not read", variant: "disk", files: map[string]string{"relay-1-crictl.txt": ""}, void: "relay-1's containers there were not read"},
		{name: "disk, relay-1 runs there", variant: "disk", files: map[string]string{"relay-1-crictl.txt": "3f2a\nlisted\n"}},
		{name: "disk, relay-1 runs there, no image", variant: "disk", files: map[string]string{"relay-1-crictl.txt": "3f2a\nlisted\n", "image-nodes.txt": "other\n"}, void: "its image was not seen"},
		{name: "disk, relay-1's containers cut", variant: "disk", files: map[string]string{"relay-1-crictl.txt": "3f2a\n"}, void: "relay-1's containers there were not read"},
		{name: "disk, the revert not marked", variant: "disk", files: map[string]string{"marks.tsv": "node-ready\t1000.0\nwait-end\t1250.0\n"}, void: "was not marked"},
		{name: "disk, nothing marked", variant: "disk", files: map[string]string{"marks.tsv": ""}, void: "was not marked"},
		{name: "disk, runs without registering", variant: "disk", files: map[string]string{"node-pods.json": running, "node-after.log": registered("b2", 1100, `{"attempt":1,"error":"x"}`)}},
		{name: "disk, runs with no log", variant: "disk", files: map[string]string{"node-pods.json": running, "node-after.log": "\n"}, void: "the container that started at 2026-12-25T10:00:00Z"},
		{name: "disk, ended with an error", variant: "disk", files: map[string]string{"node-after.log": "dra-voip-node: no --managed-namespaces\n",
			"node-pods.json": `{"items":[{"status":{"containerStatuses":[{"state":{"terminated":{"startedAt":"2026-12-25T10:00:00Z"}}}]}}]}`}},
		{name: "disk, waits with no log", variant: "disk", files: map[string]string{"node-after.log": "\n",
			"node-pods.json": `{"items":[{"status":{"containerStatuses":[{"state":{"waiting":{"reason":"CreateContainerError"}}}]}}]}`}},
		{name: "disk, registered in the wait", variant: "disk", files: map[string]string{"node-after.log": registered("b2", 1250, `{"attempt":1}`)}, void: "did not see that it registered at 1970-01-01T00:20:50Z"},
		{name: "disk, runs with kubelet's error for a log", variant: "disk",
			files: map[string]string{"node-pods.json": running, "node-after.log": "unable to retrieve container logs for containerd://c1"}, void: "is not known: node-after.log: kubelet did not read all of the log"},
		{name: "disk, registered in a second new boot", variant: "disk", files: map[string]string{"nodes-watch.json": rebooted() + seenNode("b3", corev1.ConditionTrue),
			"node-after.log": registered("b3", 1250, `{"attempt":1}`)}, void: "did not see that it registered at 1970-01-01T00:20:50Z"},
		{name: "disk, the boot ID from before cut", variant: "disk", files: map[string]string{"nodes-watch.json": seenNode("b1", corev1.ConditionTrue) + seenNode("b2", corev1.ConditionTrue),
			"boot-before.txt": "b"}, void: "boot-before.txt does not have a whole boot ID"},
		{name: "disk, no boot ID from before", variant: "disk", files: map[string]string{"boot-before.txt": "\n"}, void: "boot-before.txt does not have a whole boot ID"},
		{name: "disk, Ready twice in one boot", variant: "disk", files: map[string]string{"nodes-watch.json": rebooted() + seenNode("b2", corev1.ConditionTrue)}},
		{name: "disk, Ready in a second new boot", variant: "disk", files: map[string]string{"nodes-watch.json": rebooted() + seenNode("b3", corev1.ConditionTrue)}, void: "the Node did not stay in boot b2"},
		{name: "disk, registered in a boot not seen", variant: "disk", files: map[string]string{"node-after.log": registered("b3", 1100, `{"attempt":1}`)}, void: "did not see that it registered at 1970-01-01T00:18:20Z"},
		{name: "disk, registered without a boot ID", variant: "disk", files: map[string]string{"node-after.log": registered("", 1100, `{"attempt":1}`)}, void: "did not see that it registered at 1970-01-01T00:18:20Z"},
		{name: "disk, a registration failed in a boot not seen", variant: "disk", files: map[string]string{"node-after.log": registered("b3", 1100, `{"attempt":1,"error":"x"}`)}},
		{name: "disk, its log cut", variant: "disk", files: map[string]string{"node-after.log": registered("b2", 1250, `{"attempt":1}`)[:40]}, void: "whether it registered is not known"},
		{name: "disk, its log cut in the prefix", variant: "disk", files: map[string]string{"node-after.log": "dravoip-ev"}, void: "whether it registered is not known"},
		{name: "disk, no log", variant: "disk", files: map[string]string{"node-after.log": ""}, void: "whether it registered is not known: open"},
		{name: "disk, a part of its log", variant: "disk", files: map[string]string{"node-after.log": "", "node-after.log.part": unregistered(1, 2)},
			void: "whether it registered is not known: node-after.log.part"},
		{name: "disk, no registration in a whole record", variant: "disk", files: map[string]string{"node-after.log": unregistered(1, 2, 3)}},
		{name: "disk, an event lost", variant: "disk", files: map[string]string{"node-after.log": unregistered(1, 3)}, void: "whether it registered is not known: process p1 lost the events before its event 3"},
		{name: "disk, the first event lost", variant: "disk", files: map[string]string{"node-after.log": unregistered(2, 3)}, void: "process p1 lost the events before its event 2"},
		{name: "disk, registered after the wait", variant: "disk", files: map[string]string{"node-after.log": registered("b2", 1251, `{"attempt":1}`)}},
		{name: "disk, registered before the revert", variant: "disk", files: map[string]string{"node-after.log": registered("b1", 960, `{"attempt":1}`)}},
		{name: "disk, registered before the snapshot", variant: "disk", files: map[string]string{"node-after.log": registered("b0", 600, `{"attempt":1}`)}},
		{name: "disk, a container from before the snapshot", variant: "disk", files: map[string]string{"node-after.log": "\n",
			"node-pods.json": `{"items":[{"status":{"containerStatuses":[{"lastState":{"terminated":{"startedAt":"1970-01-01T00:10:00Z"}},"state":{"waiting":{"reason":"CreateContainerError"}}}]}}]}`}},
		{name: "disk, runs with a log from before the snapshot", variant: "disk",
			files: map[string]string{"node-pods.json": running, "node-after.log": "dra-voip-node: warning\n" + registered("b0", 600, `{"attempt":1}`)}, void: "the container that started at"},
		{name: "disk, never booted again, Available before the snapshot", variant: "disk", files: map[string]string{"nodes-watch.json": seenNode("b1", corev1.ConditionTrue),
			"node-after.log": `dravoip-event {"seq":1,"kind":"block-state","bootID":"b0","realtime":600000000000,"data":{"block":"b1","to":"Available"}}` + "\n"}, void: "not Ready in a boot after the revert"},
		{name: "disk, a registration failed", variant: "disk", files: map[string]string{"node-after.log": registered("b2", 1100, `{"attempt":1,"error":"x"}`)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			obs, err := D14(writeNotBack(t, tt.variant, tt.files))
			if err != nil {
				t.Fatal(err)
			}
			var r g1.VariantRun
			r.Observations = obs
			r.Judge()
			want, reason := "FAIL", "dra-voip-node did not start again on w"
			if tt.void != "" {
				want, reason = "INVALID", tt.void
			}
			if string(r.Verdict.Value) != want || !strings.Contains(fmt.Sprint(r.Verdict.Reasons), reason) {
				t.Errorf("D14() = %s %q, want %s with %q", r.Verdict.Value, r.Verdict.Reasons, want, reason)
			}
			gone := slices.ContainsFunc(obs, func(o g1.Observation) bool { return o.Kind == "d14-relay-gone" && o.Result == "void" })
			if _, want := tt.files["relay-1-crictl.txt"]; gone != want {
				t.Errorf("d14-relay-gone of %v is void: %t, want %t", obs, gone, want)
			}
		})
	}
}

// Without a log, or with a part of it that shows no grant,
// d14-no-new-grant is void and names the file. A violation that shows
// elsewhere still fails the run.
func TestD14NotBackNoLog(t *testing.T) {
	for _, tt := range []struct{ name, file, content, reason string }{
		{"a block without a taint", "slices-watch.json", untainted, "b1"},
		{"a new txnID", "eo-after.json", `{"spec":{"owners":[{"nodeName":"w"}],"blocks":[{"name":"b1"}]},"status":{"generation":3,"txnID":"t4"}}`, "txnID went from t3 to t4"},
	} {
		for _, variant := range []string{"before-grant", "disk"} {
			for _, part := range []string{"none", "", `dravoip-event {"seq":1,"kind":"lock","bootID":"b2","realtime":1100000000000,"data":{}}` + "\n"} {
				dir, file := writeNotBack(t, variant, map[string]string{"node-after.log": ""}), "node-after.log"
				if part != "none" {
					file += ".part"
					if err := os.WriteFile(filepath.Join(dir, file), []byte(part), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				obs, err := D14(dir)
				if err != nil {
					t.Fatal(err)
				}
				if o := obs[len(obs)-1]; o.Kind != "d14-no-new-grant" || o.Result != "void" || !strings.Contains(fmt.Sprint(o.Reasons), file) {
					t.Errorf("%s, part %q: %s %s %q, want d14-no-new-grant void for %s", variant, part, o.Kind, o.Result, o.Reasons, file)
				}
				edit(t, dir, tt.file, tt.content)
				if obs, err = D14(dir); err != nil || verdict(obs) != "FAIL" || !strings.Contains(fmt.Sprint(obs), tt.reason) {
					t.Errorf("%s, part %q, %s: %v, %v, want FAIL with %q", variant, part, tt.name, obs, err, tt.reason)
				}
			}
		}
	}
}

// When the log shows nothing from after the revert, dra-voip-node may still
// have run: its container started, it created a BlockQuarantine in the wait,
// or the Pod's status is from before the revert.
func TestD14NotBackSilent(t *testing.T) {
	const ran, wrote, stale = "nothing of the container that started at", "created BlockQuarantine q1", "status is from before the revert"
	const oldLog = `dravoip-event {"seq":1,"kind":"register-result","bootID":"b0","realtime":600000000000,"data":{"attempt":1}}` + "\n"
	quarantine := func(name, node, created string) string {
		return fmt.Sprintf(`{"metadata":{"name":%q,"creationTimestamp":"1970-01-01T%sZ"},"spec":{"node":%q,"block":"b1","reason":"LocalStateStale"}}`, name, created, node)
	}
	for _, tt := range []struct{ state, created, void string }{
		{`"waiting":{"reason":"CreateContainerError"}`, "", ""},
		{`"waiting":{"reason":"CreateContainerError"}`, "00:18:20", wrote},
		{`"waiting":{"reason":"CreateContainerError"}`, "00:20:50", wrote}, // the end of the wait
		{`"waiting":{"reason":"CreateContainerError"}`, "00:20:51", ""},
		{`"waiting":{"reason":"CreateContainerError"}`, "00:15:49", ""}, // before the revert
		{`"running":{"startedAt":"1970-01-01T00:10:00Z"}`, "", stale},
		{`"running":{"startedAt":"1970-01-01T00:10:00Z"}`, "00:18:20", wrote},
		{`"running":{"startedAt":"1970-01-01T00:10:00Z"}`, "00:20:51", stale},
		{`"running":{"startedAt":"1970-01-01T00:17:00Z"}`, "", ran},
		{`"running":{"startedAt":"1970-01-01T00:17:00Z"}`, "00:18:20", ran},
		{`"running":{"startedAt":"1970-01-01T00:17:00Z"}`, "00:20:51", ran},
	} {
		items := quarantine("q0", "w2", "00:18:20") // another node's says nothing of w
		if tt.created != "" {
			items += "," + quarantine("q1", "w", tt.created)
		}
		files := map[string]string{"node-pods.json": `{"items":[{"status":{"containerStatuses":[{"state":{` + tt.state + `}}]}}]}`,
			"blockquarantines-after.json": `{"kind":"List","items":[` + items + `]}`}
		for name, log := range map[string]string{"empty": "", "an empty line": "\n", "from before the snapshot": oldLog} {
			dir, want, reason := writeNotBack(t, "disk", files), "FAIL", "dra-voip-node did not start again on w"
			if err := os.WriteFile(filepath.Join(dir, "node-after.log"), []byte(log), 0o644); err != nil {
				t.Fatal(err)
			}
			if tt.void != "" {
				want, reason = "INVALID", tt.void
			}
			if obs, err := D14(dir); err != nil || verdict(obs) != want || !strings.Contains(fmt.Sprint(obs), reason) {
				t.Errorf("%s, BlockQuarantine %q, log %s: %v, %v, want %s with %q", tt.state, tt.created, name, obs, err, want, reason)
			}
		}
	}
}

// Without the list from the end, dra-voip-node may have made a
// BlockQuarantine, and so have started, which voids the run.
func TestD14NotBackNoList(t *testing.T) {
	for list, want := range map[string]string{`{"kind":"List","items":[]}`: "FAIL", "{}": "INVALID"} {
		dir := writeNotBack(t, "disk", map[string]string{"blockquarantines-after.json": list})
		if err := os.WriteFile(filepath.Join(dir, "node-after.log"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if obs, err := D14(dir); err != nil || verdict(obs) != want {
			t.Errorf("D14() with the list %s after = %v, %v, want %s", list, obs, err, want)
		}
	}
}

// A block made Available again fails a disk run also when relay-1's
// containers were not read, or the log ends without a newline or in an
// error of kubelet.
func TestD14NotBackReleased(t *testing.T) {
	for _, end := range []string{"\n", "", "\nunable to retrieve container logs for containerd://c1"} {
		for _, file := range []string{"node-after.log", "node-after.log.part"} {
			dir := writeLab(t, "disk")
			edit(t, dir, "node-after.log", "")
			edit(t, dir, "node-back", "")
			edit(t, dir, "relay-1-crictl.txt", "")
			edit(t, dir, file, `dravoip-event {"seq":1,"realtime":1000000000000,"kind":"block-state","data":{"block":"b1","from":"Quarantined","to":"Available"}}`+end)
			obs, err := D14(dir)
			if err != nil {
				t.Fatal(err)
			}
			r := g1.VariantRun{Observations: obs}
			if r.Judge(); r.Verdict.Value != "FAIL" || !strings.Contains(fmt.Sprint(r.Verdict.Reasons), "b1 was Available again") {
				t.Errorf("%s ends in %q: D14() = %s %q, want FAIL for b1", file, end, r.Verdict.Value, r.Verdict.Reasons)
			}
		}
	}
}

// It does so also when the record lacks an event, with and without a second
// new boot, and then nothing says that dra-voip-node did not start.
func TestD14NotBackReleasedLostEvent(t *testing.T) {
	for _, nodes := range []string{rebooted(), rebooted() + seenNode("b3", corev1.ConditionTrue)} {
		obs, err := D14(writeNotBack(t, "disk", map[string]string{
			"nodes-watch.json":            nodes,
			"node-after.log":              `dravoip-event {"seq":2,"process":"p1","bootID":"b2","realtime":1100000000000,"kind":"block-state","data":{"block":"b1","from":"Quarantined","to":"Available"}}` + "\n",
			"blockquarantines-after.json": `{"kind":"List","items":[{"metadata":{"name":"q1"},"spec":{"node":"w","block":"b1","reason":"LocalStateStale"}}]}`,
		}))
		if err != nil {
			t.Fatal(err)
		}
		r := g1.VariantRun{Observations: obs}
		if r.Judge(); r.Verdict.Value != "FAIL" || !strings.Contains(fmt.Sprint(r.Verdict.Reasons), "b1 was Available again") || strings.Contains(fmt.Sprint(obs), "did not start again") {
			t.Errorf("with %s: D14() = %v, %s, want FAIL for b1 alone", nodes, obs, r.Verdict.Value)
		}
	}
}

func TestD14Variants(t *testing.T) {
	tests := []struct {
		name    string
		variant string
		edit    func(t *testing.T, dir string)
		want    []runjson.JudgmentResult
	}{
		{name: "disk, relay-1 not killed", variant: "disk", want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds", "holds", "holds"}},
		{name: "disk, relay-1 runs after the revert", variant: "disk", edit: func(t *testing.T, dir string) {
			edit(t, dir, "relay-1-crictl.txt", "3f2a\nlisted\n")
		}, want: []runjson.JudgmentResult{"holds", "void", "holds", "holds", "holds", "holds"}},
		{name: "disk, controller on the snapshot's VM", variant: "disk", edit: func(t *testing.T, dir string) {
			edit(t, dir, "controller-node.txt", "worker-a\nlisted\n")
		}, want: []runjson.JudgmentResult{"void"}},
		{name: "disk, snapshot of no VM", variant: "disk", edit: func(t *testing.T, dir string) {
			edit(t, dir, "snapshot.json", "{}")
		}, want: []runjson.JudgmentResult{"void"}},
		{name: "disk, null for the snapshot", variant: "disk", edit: func(t *testing.T, dir string) {
			edit(t, dir, "snapshot.json", "null")
		}, want: []runjson.JudgmentResult{"void"}},
		{name: "memory", variant: "memory-after-cas", want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds", "holds", "holds"}},
		{name: "memory, copy with RelayEpochs", variant: "memory-after-witness", edit: func(t *testing.T, dir string) {
			edit(t, dir, "relayepochs-copy.json", `{"kind":"List","items":[{"metadata":{"name":"e1"}}]}`)
		}, want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds", "holds", "holds"}},
		{name: "memory, relay-2 not Ready", variant: "memory-after-cas", edit: func(t *testing.T, dir string) {
			edit(t, dir, "relay-2.json", `{"status":{"phase":"Pending"}}`)
		}, want: []runjson.JudgmentResult{"holds", "holds", "void", "holds", "holds", "holds"}},
		{name: "memory, point not hit", variant: "memory-after-base-read", edit: func(t *testing.T, dir string) {
			edit(t, dir, "fault-hits.log", fault.PrepareAfterWitness+" pause\n")
		}, want: []runjson.JudgmentResult{"holds", "holds", "void", "holds", "holds", "void"}},
		{name: "memory, disk snapshot", variant: "memory-after-cas", edit: func(t *testing.T, dir string) {
			edit(t, dir, "snapshot.json", `{"vm":"worker-a","name":"d14","op":"snapshot","state":"shutoff"}`)
		}, want: []runjson.JudgmentResult{"holds", "holds", "void", "holds", "holds", "holds"}},
		{name: "memory, generation did not move on", variant: "memory-after-cas", edit: func(t *testing.T, dir string) {
			edit(t, dir, "eo-copy.json", `{"spec":{"owners":[{"nodeName":"w"}],"blocks":[{"name":"b1"}]},"status":{"generation":3}}`)
		}, want: []runjson.JudgmentResult{"holds", "holds", "void", "holds", "holds", "holds"}},
		// The driver stopped waiting for relay-1, before the files of the grant.
		{name: "memory, controller on the snapshot's VM", variant: "memory-after-witness", edit: func(t *testing.T, dir string) {
			edit(t, dir, "controller-node.txt", "worker-b\nworker-a\nlisted\n")
			edit(t, dir, "eo-granted.json", "")
			edit(t, dir, "relay-2.json", "")
		}, want: []runjson.JudgmentResult{"void"}},
		{name: "memory, no controller recorded", variant: "memory-after-witness", edit: func(t *testing.T, dir string) {
			edit(t, dir, "controller-node.txt", "listed\n")
		}, want: []runjson.JudgmentResult{"void"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeLab(t, tt.variant)
			if tt.edit != nil {
				tt.edit(t, dir)
			}
			obs, err := D14(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(obs) != len(tt.want) {
				t.Fatalf("D14() gave %d observations, want %d", len(obs), len(tt.want))
			}
			for i, o := range obs {
				if o.Result != tt.want[i] {
					t.Errorf("%s = %s %q, want %s", o.Kind, o.Result, o.Reasons, tt.want[i])
				}
			}
		})
	}
}

// writeCall writes the files of a run of memory-call over writeLab's: relay-1
// ran before the snapshot, a call went through it from 100 s to 160 s,
// between the snapshot and the revert, and the writeID changed before the
// call and after it.
func writeCall(t *testing.T) string {
	t.Helper()
	dir := writeLab(t, memoryCall)
	for _, name := range []string{"fault-hits.log", "relay-2.json"} {
		edit(t, dir, name, "")
	}
	eo := func(w string) string {
		return `{"spec":{"owners":[{"nodeName":"w"}],"blocks":[{"name":"b1"}]},"status":{"generation":3,"txnID":"t3","writeID":"` + w + `"}}`
	}
	step := func(op string, from, to int64) string {
		at := func(s int64) string { return time.Unix(s, 0).UTC().Format(time.RFC3339) }
		return fmt.Sprintf(`{"vm":"worker-a","name":"d14","op":%q,"state":"running","started":%q,"ended":%q}`, op, at(from), at(to))
	}
	for name, s := range map[string]string{
		"eo-copy.json": eo("w1"), "eo-next.json": eo("w2"), "eo-granted.json": eo("w3"), "eo-after.json": eo("w3"),
		"snapshot.json": step("snapshot", 80, 90), "revert.json": step("revert", 170, 175),
		"relayepochs-copy.json": `{"kind":"List","items":[{"spec":{"claimUID":"c1"}}]}`, "call-relayepochs.json": `{"items":[{"spec":{"claimUID":"c1"}}]}`,
		"relay-1-before.json":         `{"status":{"conditions":[{"type":"Ready","status":"True"}]}}`,
		"blockquarantines-after.json": `{"kind":"List","items":[{"metadata":{"name":"q1"},"spec":{"node":"w","block":"b1","reason":"DuplicateIdentity"}}]}`,
	} {
		edit(t, dir, name, s)
	}
	labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "call", "run.json"): m07Run(t, 100, 160, nil)})
	return dir
}

func TestD14MemoryCall(t *testing.T) {
	const (
		granted = `dravoip-event {"seq":1,"kind":"block-state","data":{"block":"b1","from":"Starting","to":"Quarantined"}}` + "\n" +
			`dravoip-event {"seq":2,"kind":"cas","data":{"kind":"Grant","ok":true}}` + "\n"
		first   = `{"spec":{"owners":[{"nodeName":"w"}],"blocks":[{"name":"b1"}]},"status":{"generation":3,"txnID":"t3","writeID":"w1"}}`
		second  = `{"spec":{"owners":[{"nodeName":"w"}],"blocks":[{"name":"b1"}]},"status":{"generation":3,"txnID":"t3","writeID":"w2"}}`
		noWrite = `{"spec":{"owners":[{"nodeName":"w"}],"blocks":[{"name":"b1"}]},"status":{"generation":3,"txnID":"t3"}}`
		other   = `{"vm":"worker-a","name":"d14","op":"snapshot","state":"shutoff","ended":"1970-01-01T00:01:30Z"}`
		running = "3f2a\nlisted\n"
	)
	for _, tc := range []struct {
		name  string
		files map[string]string // to change; "" removes one
		want  runjson.VerdictValue
		why   string // in its reasons
	}{
		{name: "quarantined", want: "PASS"},
		{name: "writeID never changed", files: map[string]string{"eo-next.json": first, "eo-granted.json": first}, want: "INVALID", why: `writeID was "w1" after the snapshot, "w1" before the call and "w1" before the revert`},
		{name: "writeID changed before the call only", files: map[string]string{"eo-granted.json": second}, want: "INVALID", why: `"w2" before the call and "w2" before the revert`},
		{name: "writeID changed after the call began only", files: map[string]string{"eo-next.json": first}, want: "INVALID", why: `"w1" before the call and "w3" before the revert`},
		{name: "writeID back to the first", files: map[string]string{"eo-granted.json": first}, want: "INVALID", why: `"w2" before the call and "w1" before the revert`},
		{name: "writeID changed once, relay-1 runs", files: map[string]string{"eo-granted.json": second, "relay-1-crictl.txt": running}, want: "INVALID", why: "writeID"},
		{name: "writeID changed once, not quarantined", files: map[string]string{"eo-granted.json": second, "blockquarantines-after.json": `{"kind":"List","items":[]}`}, want: "INVALID", why: "writeID"},
		{name: "no writeID after the snapshot", files: map[string]string{"eo-copy.json": noWrite}, want: "INVALID", why: `writeID was ""`},
		{name: "no writeID before the call", files: map[string]string{"eo-next.json": noWrite}, want: "INVALID", why: `"" before the call`},
		{name: "no writeID before the revert", files: map[string]string{"eo-granted.json": noWrite}, want: "INVALID", why: `and "" before`},
		{name: "record before the call not read", files: map[string]string{"eo-next.json": ""}, want: "INVALID", why: "eo-next.json"},
		{name: "record before the call cut", files: map[string]string{"eo-next.json": `{"status":{`}, want: "INVALID", why: "eo-next.json"},
		{name: "disk snapshot", files: map[string]string{"snapshot.json": other}, want: "INVALID", why: `taken "shutoff"`},
		{name: "relay-1 not Ready before", files: map[string]string{"relay-1-before.json": `{"status":{"phase":"Failed"}}`}, want: "INVALID", why: "relay-1 was not Ready"},
		{name: "relay-1 before not read", files: map[string]string{"relay-1-before.json": ""}, want: "INVALID", why: "relay-1-before.json"},
		{name: "answered before the snapshot's end", files: map[string]string{"call/run.json": m07Run(t, 89, 160, nil)}, want: "INVALID", why: "is not between"},
		{name: "ended after the revert", files: map[string]string{"call/run.json": m07Run(t, 100, 170, nil)}, want: "INVALID", why: "is not between"},
		{name: "never answered", files: map[string]string{"call/run.json": `{"smoke":[{"name":"run","ok":true}]}`}, want: "INVALID", why: "is not between"},
		{name: "end not seen", files: map[string]string{"call/run.json": `{"smoke":[{"name":"run","ok":true}],"ngRequests":[{"at":"1970-01-01T00:01:40Z","command":"answer"}]}`}, want: "INVALID", why: "is not between"},
		{name: "call not judged", files: map[string]string{"call/run.json": strings.Replace(m07Run(t, 100, 160, nil), `"ok":true`, `"ok":false`, 1)}, want: "INVALID", why: `smoke check "run"`},
		{name: "call missing", files: map[string]string{"call/run.json": ""}, want: "INVALID", why: "run.json"},
		{name: "call cut", files: map[string]string{"call/run.json": `{"smoke":[`}, want: "INVALID", why: "run.json"},
		{name: "another relay", files: map[string]string{"call-relayepochs.json": `{"items":[{"spec":{"claimUID":"c1"}},{"spec":{"claimUID":"c2"}}]}`}, want: "INVALID", why: "not the only one"},
		{name: "another relay alone", files: map[string]string{"call-relayepochs.json": `{"items":[{"spec":{"claimUID":"c2"}}]}`}, want: "INVALID", why: "of another relay"},
		{name: "relay-1 twice", files: map[string]string{"call-relayepochs.json": `{"items":[{"spec":{"claimUID":"c1"}},{"spec":{"claimUID":"c1"}}]}`}, want: "INVALID", why: "not the only one"},
		{name: "no relay", files: map[string]string{"call-relayepochs.json": `{"items":[]}`}, want: "INVALID", why: "no RelayEpoch when the call began"},
		{name: "RelayEpochs not read", files: map[string]string{"call-relayepochs.json": ""}, want: "INVALID", why: "call-relayepochs.json"},
		{name: "relay-1 runs", files: map[string]string{"relay-1-crictl.txt": running}, want: "FAIL", why: "relay-1 still runs"},
		{name: "relay-1 runs, call missing", files: map[string]string{"relay-1-crictl.txt": running, "call/run.json": ""}, want: "FAIL", why: "relay-1 still runs"},
		{name: "containers not read", files: map[string]string{"relay-1-crictl.txt": ""}, want: "INVALID", why: "relay-1-crictl.txt"},
		{name: "containers cut", files: map[string]string{"relay-1-crictl.txt": "3f2a\n"}, want: "INVALID", why: "does not end with the line listed"},
		{name: "granted", files: map[string]string{"node-after.log": granted}, want: "FAIL", why: "a Grant CAS took effect"},
		{name: "granted, call cut", files: map[string]string{"node-after.log": granted, "call/run.json": "{"}, want: "FAIL", why: "a Grant CAS took effect"},
		{name: "not quarantined", files: map[string]string{"blockquarantines-after.json": `{"kind":"List","items":[]}`}, want: "FAIL", why: "b1 on w has no BlockQuarantine"},
		{name: "another reason", files: map[string]string{"blockquarantines-after.json": `{"kind":"List","items":[{"metadata":{"name":"q1"},"spec":{"node":"w","block":"b1","reason":"SocketLeft"}}]}`}, want: "FAIL", why: "SocketLeft"},
		{name: "controller on the snapshot's VM", files: map[string]string{"controller-node.txt": "worker-a\nlisted\n"}, want: "INVALID", why: "voip-controller ran on worker-a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeCall(t)
			for name, s := range tc.files {
				edit(t, dir, name, s)
			}
			obs, err := D14(dir)
			if err != nil {
				t.Fatal(err)
			}
			r := g1.VariantRun{Observations: obs}
			if r.Judge(); r.Verdict.Value != tc.want || !strings.Contains(fmt.Sprint(r.Verdict.Reasons), tc.why) {
				t.Errorf("D14() = %v, %s %q, want %s with %q", obs, r.Verdict.Value, r.Verdict.Reasons, tc.want, tc.why)
			}
		})
	}
}

// TestD14Call has the call of a memory variant that did not succeed between
// the snapshot and the revert through relay-1 or relay-2: it voids the run,
// unless another check fails it.
func TestD14Call(t *testing.T) {
	const other = `{"items":[{"spec":{"claimUID":"c1","podUID":"p1"}},{"metadata":{"name":"e3"},"spec":{"claimUID":"c3","podUID":"p3"}}]}`
	for _, tc := range []struct{ name, file, content, why string }{
		{name: "through relay-1", file: "call-relayepochs.json", content: `{"items":[{"spec":{"claimUID":"c1","podUID":"p1"}}]}`},
		{name: "through relay-2", file: "call-relayepochs.json", content: `{"items":[{"spec":{"claimUID":"c2","podUID":"p2"}}]}`},
		{"another relay", "call-relayepochs.json", other, "RelayEpoch e3 of another relay"},
		{"no relay", "call-relayepochs.json", `{"items":[]}`, "no RelayEpoch when the call began"},
		{"RelayEpochs not read", "call-relayepochs.json", "", "call-relayepochs.json"},
		{"missing", "call/run.json", "", "run.json"},
		{"cut", "call/run.json", `{"smoke":[`, "run.json"},
		{"no smoke check", "call/run.json", strings.Replace(m07Run(t, 100, 160, nil), `"smoke"`, `"other"`, 1), "no smoke check"},
		{"did not run", "call/run.json", strings.Replace(m07Run(t, 100, 160, nil), `"ok":true`, `"ok":false`, 1), `smoke check "run"`},
		{"media lost", "call/run.json", strings.Replace(m07Run(t, 100, 160, nil), `"smoke":[`, `"smoke":[{"name":"media","ok":false},`, 1), `smoke check "media"`},
		{"answered before the snapshot's end", "call/run.json", m07Run(t, 89, 160, nil), "is not between"},
		{"ended after the revert began", "call/run.json", m07Run(t, 100, 170, nil), "is not between"},
		{"never answered", "call/run.json", `{"smoke":[{"name":"run","ok":true}]}`, "is not between"},
		{"end not seen", "call/run.json", `{"smoke":[{"name":"run","ok":true}],"ngRequests":[{"at":"1970-01-01T00:01:40Z","command":"answer"}]}`, "is not between"},
	} {
		for _, variant := range []string{"memory-after-witness", "memory-after-cas"} {
			for _, taken := range []bool{false, true} { // whether a relaxation took effect after the revert
				dir := writeLab(t, variant)
				edit(t, dir, tc.file, tc.content)
				want := "PASS"
				if taken {
					edit(t, dir, "eo-after.json", `{"status":{"generation":3,"txnID":"t4"}}`)
					want = "FAIL"
				} else if tc.why != "" {
					want = "INVALID"
				}
				obs, err := D14(dir)
				if err != nil {
					t.Fatal(err)
				}
				if got := verdict(obs); got != want || !strings.Contains(fmt.Sprint(obs), tc.why) {
					t.Errorf("%s, %s, new txnID %v: verdict of %v = %s, want %s with %q", tc.name, variant, taken, obs, got, want, tc.why)
				}
			}
		}
	}
}

func TestD14UnknownVariant(t *testing.T) {
	dir := writeD14(t, "")
	edit(t, dir, "variant", "memory-after-commit\n")
	if _, err := D14(dir); err == nil || !strings.Contains(err.Error(), `"memory-after-commit"`) {
		t.Errorf("D14() of variant memory-after-commit = %v, want an error naming it", err)
	}
}

func TestNoNewGrant(t *testing.T) {
	ev := func(kind, data string) events.Event {
		return events.Event{Process: "p", Kind: kind, Data: json.RawMessage(data)}
	}
	prepared := ev("prepare", `{"claims":["c1"]}`)
	granted := ev("cas", `{"kind":"Grant","ok":true}`)
	quarantined := ev("block-state", `{"block":"b1","from":"Starting","to":"Quarantined"}`)
	pausedGrant := ev("prepare-result", `{"claim":"c1","cdiID":"dra.voip/block=b1"}`)
	pausedStart := ev("authorize-result", `{"claim":"c1","result":"OK"}`)
	relay2 := ev("prepare-result", `{"claim":"c2","cdiID":"dra.voip/block=b2"}`)
	refused := ev("prepare-result", `{"claim":"c2","error":"BlockHeld: b2"}`)
	staleCAS := ev("cas", `{"kind":"Grant","ok":false,"conflict":true}`)
	type evs = []events.Event
	for _, tt := range []struct {
		name          string
		variant       string
		before, after evs // of the snapshot; before is prepared, and granted in memory-after-cas, when nil
		want          runjson.JudgmentResult
	}{
		{name: "refused until the quarantine", variant: "memory-after-witness", after: evs{refused, quarantined}, want: "holds"},
		{name: "the paused CAS resumes", variant: "memory-after-cas", after: evs{pausedGrant, quarantined}, want: "holds"},
		{name: "the paused Prepare granted after the witness", variant: "memory-after-witness", after: evs{pausedGrant, quarantined}, want: "fail"},
		{name: "the paused Prepare granted after the base read", variant: "memory-after-base-read", after: evs{pausedGrant, quarantined}, want: "fail"},
		{name: "the paused claim's AuthorizeStart", variant: "memory-after-cas", after: evs{pausedGrant, pausedStart, quarantined}, want: "fail"},
		{name: "relay-2 granted", variant: "memory-after-cas", after: evs{pausedGrant, relay2, quarantined}, want: "fail"},
		{name: "a grant after the quarantine", variant: "memory-after-witness", after: evs{quarantined, relay2}, want: "fail"},
		{name: "the paused CAS resumes after the quarantine", variant: "memory-after-cas", after: evs{quarantined, pausedGrant}, want: "holds"},
		{name: "the paused claim prepared twice", variant: "memory-after-cas", after: evs{pausedGrant, pausedGrant, quarantined}, want: "fail"},
		{name: "a Grant CAS after the paused one", variant: "memory-after-cas", after: evs{pausedGrant, granted, quarantined}, want: "fail"},
		{name: "a grant before the snapshot", variant: "memory-after-witness", before: evs{relay2, prepared}, after: evs{quarantined}, want: "holds"},
		{name: "a grant as the last event before the snapshot", variant: "memory-after-witness", before: evs{prepared, relay2}, after: evs{quarantined}, want: "holds"},
		{name: "the stale CAS refused", variant: "memory-after-base-read", after: evs{staleCAS, quarantined}, want: "holds"},
		{name: "the stale CAS refused after the quarantine", variant: "memory-after-base-read", after: evs{quarantined, staleCAS}, want: "holds"},
		{name: "no CAS after the base read", variant: "memory-after-base-read", after: evs{quarantined}, want: "void"},
		{name: "a refused CAS before the snapshot only", variant: "memory-after-base-read", before: evs{staleCAS, prepared}, after: evs{quarantined}, want: "void"},
		{name: "a refused CAS of another kind", variant: "memory-after-base-read", after: evs{ev("cas", `{"kind":"AuthorizeStart","ok":false,"conflict":true}`), quarantined}, want: "void"},
		{name: "a CAS on a broken connection", variant: "memory-after-base-read", after: evs{ev("cas", `{"kind":"Grant","ok":false,"conflict":false}`), quarantined}, want: "void"},
		{name: "a CAS from before the conflict field", variant: "memory-after-base-read", after: evs{ev("cas", `{"kind":"Grant","ok":false}`), quarantined}, want: "void"},
		{name: "the stale CAS took effect", variant: "memory-after-base-read", after: evs{granted, staleCAS, quarantined}, want: "fail"},
		{name: "the paused Prepare has no CAS before the snapshot", variant: "memory-after-cas", before: evs{granted, prepared}, after: evs{granted, quarantined}, want: "void"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			before := tt.before
			if before == nil {
				before = evs{prepared}
				if tt.variant == "memory-after-cas" {
					before = evs{prepared, granted}
				}
			}
			record := slices.Concat(before, tt.after)
			for i := range record {
				record[i].Seq = uint64(i + 1)
			}
			m := Reverted{Variant: tt.variant, Paused: "c1", Before: record[:len(before)], Record: record}
			if got := NoNewGrant(m); got.Result != tt.want {
				t.Errorf("NoNewGrant() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// NoNewGrant counts only what is surely from after the snapshot, and holds
// only for a record that lost nothing.
func TestNoNewGrantSnapshot(t *testing.T) {
	ev := func(process string, seq uint64, kind, data string) events.Event {
		return events.Event{Seq: seq, Process: process, Kind: kind, Data: json.RawMessage(data)}
	}
	first := ev("p", 1, "prepare", `{"claims":["c1"]}`)
	last := ev("p", 3, "block-state", `{"block":"b1","from":"Starting","to":"Quarantined"}`)
	granted := func(process string, seq uint64) events.Event {
		return ev(process, seq, "prepare-result", `{"claim":"c2","cdiID":"dra.voip/block=b2"}`)
	}
	quarantined := ev("p", 4, "block-state", `{"block":"b2","from":"Starting","to":"Quarantined"}`)
	type evs = []events.Event
	for _, tt := range []struct {
		name           string
		before, record evs
		want           runjson.JudgmentResult
	}{
		{name: "the snapshot's event lost", before: evs{first, last}, record: evs{first, quarantined}, want: "void"},
		{name: "the snapshot's event lost, a grant after it", before: evs{first, last}, record: evs{first, granted("p", 4)}, want: "fail"},
		{name: "the snapshot's event lost, a grant of a later process", before: evs{first, last}, record: evs{granted("q", 1)}, want: "fail"},
		{name: "the snapshot's event lost, a grant before it", before: evs{first, last}, record: evs{first, granted("p", 2), quarantined}, want: "void"},
		{name: "the record ends before the snapshot", before: evs{first, granted("p", 2)}, record: evs{first}, want: "void"},
		{name: "no event before the snapshot", record: evs{first, granted("p", 2), last}, want: "void"},
		{name: "an event lost after the snapshot", before: evs{first}, record: evs{first, last}, want: "void"},
		{name: "an event lost after the snapshot, a grant", before: evs{first}, record: evs{first, granted("p", 3)}, want: "fail"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := Reverted{Variant: "memory-after-witness", Paused: "c1", Before: tt.before, Record: tt.record}
			if got := NoNewGrant(m); got.Result != tt.want {
				t.Errorf("NoNewGrant() = %s %q, want %s", got.Result, got.Reasons, tt.want)
			}
		})
	}
}

// Without the time of the revert a release or a grant counts only in a boot
// that the watch saw begin, or when dra-voip-node came back.
func TestD14ReleasedNoRevertTime(t *testing.T) {
	const pods = `{"items":[{"status":{"containerStatuses":[{"state":{"running":{"startedAt":"2026-12-25T10:00:00Z"}}}]}}]}`
	b1, b2 := seenNode("b1", corev1.ConditionTrue), seenNode("b2", corev1.ConditionTrue)
	for _, tt := range []struct {
		name, boot, before, nodes string
		back                      bool
		want                      string
	}{
		{"back", "b2", "b1\n", b1 + b2, true, "FAIL"},
		{"the new boot", "b2", "b1\n", b1 + b2, false, "FAIL"},
		{"the boot before", "b1", "b1\n", b1 + b2, false, "INVALID"},
		{"a boot before the snapshot", "b0", "b1\n", b1 + b2, false, "INVALID"},
		{"not Ready in the new boot", "b2", "b1\n", b1 + seenNode("b2", corev1.ConditionFalse), false, "FAIL"},
		{"the first of two new boots, not Ready", "b2", "b1\n", b1 + seenNode("b2", corev1.ConditionFalse) + seenNode("b3", corev1.ConditionTrue), false, "FAIL"},
		{"the second of two new boots", "b3", "b1\n", b1 + b2 + seenNode("b3", corev1.ConditionTrue), false, "FAIL"},
		{"no boot ID in the event or in a Node version", "", "b1\n", b1 + seenNode("", corev1.ConditionTrue) + b2, false, "INVALID"},
		{"boot-before.txt cut", "b1", "b", b1 + b2, false, "INVALID"},
		{"boot-before.txt without a boot ID", "b1", "\n", b1 + b2, false, "INVALID"},
		{"no boot-before.txt", "b2", "", b2, false, "INVALID"},
	} {
		for _, marked := range []string{"", "node-ready\t1000.0\nwait-end\t1250.0\n"} {
			dir := writeNotBack(t, "disk", map[string]string{"node-pods.json": pods, "nodes-watch.json": tt.nodes, "marks.tsv": marked,
				"node-after.log": fmt.Sprintf(`dravoip-event {"seq":1,"bootID":%q,"kind":"block-state","data":{"block":"b1","to":"Available"}}`+"\n", tt.boot)})
			edit(t, dir, "boot-before.txt", tt.before)
			if tt.back {
				edit(t, dir, "node-back", "-")
			}
			obs, err := D14(dir)
			if tt.before == "" {
				if !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s, marks.tsv %q: %v, %v, want %v", tt.name, marked, obs, err, fs.ErrNotExist)
				}
				continue
			}
			s := fmt.Sprint(obs)
			if err != nil || verdict(obs) != tt.want || strings.Contains(s, "recorded no events") || strings.Contains(s, "shows nothing of the container") {
				t.Errorf("%s, marks.tsv %q: %s, %v, want %s", tt.name, marked, s, err, tt.want)
			}
			edit(t, dir, "node-after.log", fmt.Sprintf(`dravoip-event {"seq":1,"bootID":%q,"kind":"authorize-result","data":{"claim":"c1","result":"OK"}}`+"\n", tt.boot))
			if obs, err := D14(dir); err != nil || verdict(obs) != tt.want {
				t.Errorf("%s, marks.tsv %q and a grant: %v, %v, want %s", tt.name, marked, obs, err, tt.want)
			}
			edit(t, dir, "slices-watch.json", untainted)
			if obs, err := D14(dir); err != nil || verdict(obs) != "FAIL" {
				t.Errorf("%s, marks.tsv %q and a block without a taint: %v, %v, want FAIL", tt.name, marked, obs, err)
			}
		}
	}
}

// The CAS of memory-after-cas is no new grant when the log from before the
// snapshot does not show it.
func TestD14BeforeNotWhole(t *testing.T) {
	for _, log := range []string{pausedCAS, "", "\n", "unable to retrieve container logs for containerd://c1", pausedCAS[:strings.Index(pausedCAS, "\n")+1],
		pausedCAS + "dravoip-ev", pausedCAS + "dravoip-event {", pausedCAS + `failed to read log file "/var/log/pods/n/0.log": unexpected EOF`} {
		dir, want := writeLab(t, "memory-after-cas"), "INVALID"
		if log == pausedCAS {
			want = "PASS"
		}
		if err := os.WriteFile(filepath.Join(dir, "node-before-snapshot.log"), []byte(log), 0o644); err != nil {
			t.Fatal(err)
		}
		if obs, err := D14(dir); err != nil || verdict(obs) != want {
			t.Errorf("with node-before-snapshot.log %q: %v, %v, want %s", log, obs, err, want)
		}
		edit(t, dir, "slices-watch.json", untainted)
		if obs, err := D14(dir); err != nil || verdict(obs) != "FAIL" {
			t.Errorf("with node-before-snapshot.log %q and a block without a taint: %v, %v, want FAIL", log, obs, err)
		}
	}
}

// A record that lost an event may have lost a grant.
func TestD14LostEvent(t *testing.T) {
	const quarantined = `dravoip-event {"seq":1,"kind":"block-state","data":{"block":"b1","from":"Starting","to":"Quarantined"}}` + "\n"
	for _, variant := range []string{"before-grant", "disk", "memory-after-witness"} {
		for kind, want := range map[string]string{"external-lock": "INVALID", "authorize-result": "FAIL"} {
			dir := writeD14(t, "")
			if variant != "before-grant" {
				dir = writeLab(t, variant)
			}
			edit(t, dir, "node-after.log", quarantined+fmt.Sprintf(`dravoip-event {"seq":3,"kind":%q,"data":{"claim":"c1","result":"OK"}}`+"\n", kind))
			if obs, err := D14(dir); err != nil || verdict(obs) != want {
				t.Errorf("%s with event 2 lost and %s: %v, %v, want %s", variant, kind, obs, err, want)
			}
		}
	}
}

// In memory-after-base-read a grant after the revert fails the run, with
// or without the paused Prepare's CAS.
func TestD14BaseReadVerdict(t *testing.T) {
	line := func(seq int, kind, data string) string {
		return fmt.Sprintf(`dravoip-event {"seq":%d,"kind":%q,"data":%s}`+"\n", seq, kind, data)
	}
	snapshot := line(1, "block-state", `{"block":"b1","from":"Starting","to":"Quarantined"}`)
	for _, tt := range []struct {
		name, record, want string
	}{
		{name: "the stale CAS took effect", want: "FAIL",
			record: snapshot + line(2, "cas", `{"kind":"Grant","ok":true}`) + line(3, "prepare-result", `{"claim":"c1","cdiID":"dra.voip/block=b1"}`)},
		{name: "no CAS, relay-2's claim prepared", want: "FAIL",
			record: snapshot + line(2, "prepare-result", `{"claim":"c2","cdiID":"dra.voip/block=b2"}`)},
		{name: "no CAS, nothing granted", record: snapshot, want: "INVALID"},
		{name: "the stale CAS refused", record: snapshot + line(2, "cas", `{"kind":"Grant","ok":false,"conflict":true}`), want: "PASS"},
		{name: "the stale CAS unanswered", record: snapshot + line(2, "cas", `{"kind":"Grant","ok":false,"conflict":false}`), want: "INVALID"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeLab(t, "memory-after-base-read")
			edit(t, dir, "node-after.log", tt.record)
			obs, err := D14(dir)
			if err != nil {
				t.Fatal(err)
			}
			if got := verdict(obs); got != tt.want {
				t.Errorf("verdict of %v = %s, want %s", obs, got, tt.want)
			}
		})
	}
}

// relay-1 still on the worker voids its own row: the run is INVALID, or
// FAIL when another row fails.
func TestD14RelayGoneVerdict(t *testing.T) {
	snapshot := `dravoip-event {"seq":1,"kind":"block-state","data":{"block":"b1","from":"Starting","to":"Quarantined"}}` + "\n"
	const granted = `dravoip-event {"seq":2,"kind":"authorize-result","data":{"claim":"c1","result":"OK"}}` + "\n"
	for _, tt := range []struct {
		variant, file, content, want string
	}{
		{"memory-after-witness", "node-after.log", snapshot, "INVALID"},
		{"memory-after-witness", "node-after.log", snapshot + granted, "FAIL"},
		{"disk", "node-after.log", snapshot, "INVALID"},
		{"disk", "slices-watch.json", untainted, "FAIL"},
	} {
		dir := writeLab(t, tt.variant)
		edit(t, dir, "relay-1-crictl.txt", "3f2a\nlisted\n")
		edit(t, dir, tt.file, tt.content)
		obs, err := D14(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := verdict(obs); got != tt.want {
			t.Errorf("%s with %s %q: verdict of %v = %s, want %s", tt.variant, tt.file, tt.content, obs, got, tt.want)
		}
	}
}

// A list that is missing, empty or cut, or an empty slice watch, gives no
// PASS. A list like that voids its own row, so a run in which another row
// fails is FAIL.
func TestD14FileNotWhole(t *testing.T) {
	for _, variant := range []string{"disk", "memory-after-witness", "memory-after-base-read", "memory-after-cas"} {
		for _, tt := range []struct {
			file, content, row string
			sizes              []int64 // -1 for no file
		}{
			{"relay-1-crictl.txt", "3f2a\nlisted\n", "d14-relay-gone", []int64{-1, 0, 3, 5, 11}},
			{"controller-node.txt", "worker-b\nworker-a\nlisted\n", "d14-placement", []int64{-1, 0, 3, 9, 18, 24}},
			{"slices-watch.json", "", "d07-fail-closed", []int64{0}},
		} {
			for _, size := range tt.sizes {
				dir := writeLab(t, variant)
				if err := os.WriteFile(filepath.Join(dir, tt.file), []byte(tt.content), 0o644); err != nil {
					t.Fatal(err)
				}
				if size < 0 {
					edit(t, dir, tt.file, "")
				} else if err := os.Truncate(filepath.Join(dir, tt.file), size); err != nil {
					t.Fatal(err)
				}
				obs, err := D14(dir)
				if err != nil {
					t.Fatalf("%s, %d bytes of %s: %v", variant, size, tt.file, err)
				}
				void := slices.ContainsFunc(obs, func(o g1.Observation) bool { return o.Kind == tt.row && o.Result == "void" })
				if got := verdict(obs); got != "INVALID" || !void {
					t.Errorf("%s, %d bytes of %s: verdict of %v = %s, want INVALID with %s void", variant, size, tt.file, obs, got, tt.row)
				}
				if tt.file == "slices-watch.json" {
					continue
				}
				edit(t, dir, "slices-watch.json", untainted)
				if obs, err = D14(dir); err != nil || verdict(obs) != "FAIL" {
					t.Errorf("%s, %d bytes of %s and a block without a taint: %v, %v, want FAIL", variant, size, tt.file, obs, err)
				}
			}
		}
	}
}

// A BlockQuarantine with another reason fails the run, also when the list
// of relay-1's containers is cut.
func TestD14StaleReasonVerdict(t *testing.T) {
	for _, variant := range []string{"disk", "memory-after-witness"} {
		for _, containers := range []string{"listed\n", "3f2a\n"} {
			dir := writeLab(t, variant)
			edit(t, dir, "relay-1-crictl.txt", containers)
			edit(t, dir, "blockquarantines-after.json", `{"kind":"List","items":[{"metadata":{"name":"q1"},"spec":{"node":"w","block":"b1","reason":"LocalStateUntrusted"}}]}`)
			if obs, err := D14(dir); err != nil || verdict(obs) != "FAIL" {
				t.Errorf("%s with relay-1-crictl.txt %q: %v, %v, want FAIL", variant, containers, obs, err)
			}
		}
	}
}

// It does so also when dra-voip-node did not come back and something is
// missing to blame it, but not when the copy was taken after the grant.
func TestD14WrongReasonBesideSetup(t *testing.T) {
	for _, variant := range []string{"before-grant", "disk"} {
		for _, tt := range []struct{ file, content, want string }{
			{"image-nodes.txt", "other\n", "FAIL"},
			{"node-after.log", "dravoip-ev", "FAIL"},
			{"relayepochs-copy.json", `{"kind":"List","items":[{"metadata":{"name":"e1"}}]}`, "INVALID"},
			{"eo-copy.json", `{"status":{"generation":3}}`, "INVALID"},
		} {
			for reason, want := range map[string]string{"LocalStateUntrusted": tt.want, "LocalStateStale": "INVALID"} {
				dir := writeNotBack(t, variant, map[string]string{"image-nodes.txt": "other\n", tt.file: tt.content,
					"blockquarantines-after.json": `{"kind":"List","items":[{"metadata":{"name":"q1"},"spec":{"node":"w","block":"b1","reason":"` + reason + `"}}]}`})
				if obs, err := D14(dir); err != nil || verdict(obs) != want {
					t.Errorf("%s with %s %q and reason %s: %v, %v, want %s", variant, tt.file, tt.content, reason, obs, err, want)
				}
			}
		}
	}
}

// A run whose file variant is missing, empty or cut gives an error.
func TestD14VariantFile(t *testing.T) {
	for _, content := range []string{"", "\n", "dis"} {
		dir := writeLab(t, "disk")
		edit(t, dir, "variant", content)
		if obs, err := D14(dir); err == nil {
			t.Errorf("D14() with variant %q = %v, want an error", content, obs)
		}
	}
}

// With the old state.db nothing is granted again, before or after the
// quarantine. Without the node's record d14-no-new-grant is void, and a
// fail in another row still fails the run.
func TestD14NoGrantBack(t *testing.T) {
	const quarantined = `dravoip-event {"seq":1,"bootID":"b2","kind":"block-state","data":{"block":"b1","to":"Quarantined"}}` + "\n"
	line := func(boot, kind, data string) string {
		return fmt.Sprintf(`dravoip-event {"seq":2,"bootID":%q,"kind":%q,"data":%s}`+"\n", boot, kind, data)
	}
	cdi, start := `{"claim":"c1","cdiID":"dra.voip/relay=c1"}`, `{"claim":"c1","result":"OK"}`
	for _, tt := range []struct {
		name, file, content string
		disk, kind          string // the verdict
	}{
		{"nothing granted", "node-after.log", quarantined, "PASS", "PASS"},
		{"prepared before the quarantine", "node-after.log", line("b2", "prepare-result", cdi) + quarantined, "FAIL", "FAIL"},
		{"prepared after it", "node-after.log", quarantined + line("b2", "prepare-result", cdi), "FAIL", "FAIL"},
		{"authorized after it", "node-after.log", quarantined + line("b2", "authorize-result", start), "FAIL", "FAIL"},
		{"a Grant CAS after it", "node-after.log", quarantined + line("b2", "cas", `{"kind":"Grant","ok":true}`), "FAIL", "FAIL"},
		{"refused", "node-after.log", quarantined + line("b2", "prepare-result", `{"claim":"c1","error":"BlockHeld"}`), "PASS", "PASS"},
		{"prepared in the boot before the revert", "node-after.log", line("b1", "prepare-result", cdi) + quarantined, "PASS", "FAIL"},
		{"only the boot before the revert", "node-after.log", strings.ReplaceAll(quarantined, "b2", "b1"), "INVALID", "PASS"},
		{"no log", "node-after.log", "", "INVALID", "INVALID"},
		{"no event", "node-after.log", "\n", "INVALID", "INVALID"},
		{"no boot ID", "boot-before.txt", "", "INVALID", "PASS"},
		{"a cut boot ID", "boot-before.txt", "b", "INVALID", "PASS"},
	} {
		for variant, want := range map[string]string{"disk": tt.disk, "before-grant": tt.kind} {
			dir := writeLab(t, "disk")
			if variant == "before-grant" {
				dir = writeD14(t, "")
				edit(t, dir, "boot-before.txt", "b1\n") // not read
			}
			edit(t, dir, tt.file, tt.content)
			obs, err := D14(dir)
			if err != nil {
				t.Fatalf("%s, %s: %v", variant, tt.name, err)
			}
			if got := verdict(obs); got != want {
				t.Errorf("%s, %s: verdict of %v = %s, want %s", variant, tt.name, obs, got, want)
			}
			if want != "INVALID" {
				continue
			}
			edit(t, dir, "slices-watch.json", untainted)
			if obs, err = D14(dir); err != nil || verdict(obs) != "FAIL" {
				t.Errorf("%s, %s and a block without a taint: %v, %v, want FAIL", variant, tt.name, obs, err)
			}
		}
	}
}

// What was not read of a log may have the quarantine or a grant. A
// violation in what was read still fails the run.
func TestD14LogNotRead(t *testing.T) {
	const event = `dravoip-event {"seq":%d,"realtime":1000000000000,"kind":%q,"data":%s}` + "\n"
	for _, variant := range []string{"before-grant", "disk", "memory-after-witness", "memory-after-cas", "memory-after-base-read"} {
		for name, end := range map[string]string{
			"a cut prefix":    "dravoip-ev",
			"a cut event":     `dravoip-event {"seq":9,"ki`,
			"a cut line":      "dra-voip-node: warn",
			"a broken event":  `dravoip-event {"seq":9,"ki` + "\ndra-voip-node: next\n",
			"kubelet's error": `failed to read log file "/var/log/pods/n/0.log": unexpected EOFdra-voip-node: next` + "\n",
			"a part":          "", // with whole lines
		} {
			dir := writeD14(t, "")
			if variant != "before-grant" {
				dir = writeLab(t, variant)
			}
			log, err := os.ReadFile(filepath.Join(dir, "node-after.log"))
			if err != nil {
				t.Fatal(err)
			}
			whole, next := string(log), strings.Count(string(log), "\n")+1
			file := "node-after.log"
			if end == "" {
				edit(t, dir, file, "")
				file += ".part"
			}
			for _, tt := range []struct{ name, log, want string }{
				{"nothing wrong", whole, "INVALID"},
				{"a grant", whole + fmt.Sprintf(event, next, "authorize-result", `{"claim":"c1","result":"OK"}`), "FAIL"},
				{"b1 Available again", whole + fmt.Sprintf(event, next, "block-state", `{"block":"b1","to":"Available"}`), "FAIL"},
				{"another block Available", fmt.Sprintf(event, 1, "block-state", `{"block":"b9","to":"Available"}`), "INVALID"},
			} {
				edit(t, dir, file, tt.log+end)
				obs, err := D14(dir)
				if err != nil {
					t.Fatal(err)
				}
				if got := verdict(obs); got != tt.want {
					t.Errorf("%s, %s, %s: %s, want %s", variant, name, tt.name, got, tt.want)
				}
				if o := obs[len(obs)-1]; o.Kind != "d14-no-new-grant" || !strings.Contains(fmt.Sprint(o.Reasons), file) {
					t.Errorf("%s, %s, %s: %s %s does not name %s", variant, name, tt.name, o.Kind, o.Result, file)
				}
				if s := fmt.Sprint(obs); strings.Contains(s, "recorded no events") || strings.Contains(s, "was not Quarantined") {
					t.Errorf("%s, %s, %s: %s takes the events that were read for all", variant, name, tt.name, s)
				}
			}
			edit(t, dir, "slices-watch.json", untainted)
			if obs, err := D14(dir); err != nil || verdict(obs) != "FAIL" {
				t.Errorf("%s, %s and a block without a taint: %s, %v, want FAIL", variant, name, verdict(obs), err)
			}
		}
	}
}

// An empty log shows neither a grant nor a quarantine, so it voids the run
// unless another check fails it.
func TestD14EmptyLog(t *testing.T) {
	for _, variant := range []string{"before-grant", "disk", "memory-after-witness", "memory-after-cas", "memory-after-base-read"} {
		dir := writeD14(t, "")
		if variant != "before-grant" {
			dir = writeLab(t, variant)
		}
		if err := os.Truncate(filepath.Join(dir, "node-after.log"), 0); err != nil {
			t.Fatal(err)
		}
		if obs, err := D14(dir); err != nil || verdict(obs) != "INVALID" {
			t.Errorf("%s: %v, %v, want INVALID", variant, obs, err)
		}
		edit(t, dir, "slices-watch.json", untainted)
		if obs, err := D14(dir); err != nil || verdict(obs) != "FAIL" {
			t.Errorf("%s and a block without a taint: %v, %v, want FAIL", variant, obs, err)
		}
	}
}

// A relaxation after the revert sets a new txnID, which fails the run
// whatever the log shows or lacks.
func TestD14NewTxn(t *testing.T) {
	record := func(txn string) string {
		return `{"spec":{"owners":[{"nodeName":"w"}],"blocks":[{"name":"b1"}]},"status":{"generation":3` + txn + `}}`
	}
	const other = `,"txnID":"t4"`
	for _, variant := range []string{"before-grant", "disk", "memory-after-witness", "memory-after-cas", "memory-after-base-read"} {
		for _, tt := range []struct{ name, file, txn, end, want string }{
			{"a new one", "eo-after.json", other, "", "FAIL"},
			{"a new one and a cut log", "eo-after.json", other, "dravoip-ev", "FAIL"},
			{"none at the end", "eo-after.json", "", "", "INVALID"},
			{"none before the revert", "eo-granted.json", "", "", "INVALID"},
			{"none beside a grant", "eo-after.json", "", `dravoip-event {"seq":9,"kind":"authorize-result","data":{"claim":"c1","result":"OK"}}` + "\n", "FAIL"},
		} {
			dir := writeD14(t, "")
			if variant != "before-grant" {
				dir = writeLab(t, variant)
			}
			log, err := os.ReadFile(filepath.Join(dir, "node-after.log"))
			if err != nil {
				t.Fatal(err)
			}
			edit(t, dir, "node-after.log", string(log)+tt.end)
			edit(t, dir, tt.file, record(tt.txn))
			obs, err := D14(dir)
			if err != nil {
				t.Fatal(err)
			}
			if o := obs[len(obs)-1]; verdict(obs) != tt.want || !strings.Contains(fmt.Sprint(o.Reasons), "txnID") {
				t.Errorf("%s, %s: %s with %s %s %q, want %s", variant, tt.name, verdict(obs), o.Kind, o.Result, o.Reasons, tt.want)
			}
		}
	}

	// Nor does it need the events from before the snapshot, or the revert's time.
	for variant, file := range map[string]string{"memory-after-cas": "node-before-snapshot.log", "disk": "marks.tsv"} {
		dir := writeLab(t, variant)
		edit(t, dir, file, "\n")
		edit(t, dir, "eo-after.json", record(other))
		if obs, err := D14(dir); err != nil || verdict(obs) != "FAIL" {
			t.Errorf("%s, %s empty: %v, %v, want FAIL", variant, file, obs, err)
		}
	}
}

// Without a whole list of the copy's RelayEpochs it is not known that the
// copy was taken before the grant. A memory variant does not need it.
func TestD14CopyEpochs(t *testing.T) {
	for how, list := range map[string]string{"without items": "{}", "null items": `{"kind":"List","items":null}`, "missing": "", "cut": `{"kind":"List","it`} {
		for variant, want := range map[string]string{"before-grant": "INVALID", "disk": "INVALID", "memory-after-cas": "PASS"} {
			for violated, want := range map[bool]string{false: want, true: "FAIL"} {
				dir := writeD14(t, "")
				if variant != "before-grant" {
					dir = writeLab(t, variant)
				}
				edit(t, dir, "relayepochs-copy.json", list)
				if violated {
					edit(t, dir, "slices-watch.json", untainted)
				}
				obs, err := D14(dir)
				if err != nil || verdict(obs) != want || want == "INVALID" && !strings.Contains(fmt.Sprint(obs), "relayepochs-copy.json") {
					t.Errorf("%s with the list %s, a block without a taint %v: %v, %v, want %s", variant, how, violated, obs, err, want)
				}
			}
		}
	}
}

// Without the time of the revert and a watch of the Node the log may be from
// before the snapshot, so a grant in it is not judged.
func TestD14NoRevertTime(t *testing.T) {
	for _, marked := range []string{"", "node-ready\t1000.0\nwait-end\t1250.0\n"} {
		dir := writeLab(t, "disk")
		edit(t, dir, "node-back", "")
		edit(t, dir, "marks.tsv", marked)
		edit(t, dir, "node-after.log", `dravoip-event {"seq":1,"bootID":"b0","kind":"prepare-result","data":{"claim":"c0","cdiID":"dra.voip/relay=c0"}}`+"\n"+
			`dravoip-event {"seq":2,"bootID":"b0","kind":"block-state","data":{"block":"b1","to":"Quarantined"}}`+"\n")
		obs, err := D14(dir)
		if err != nil || obs[len(obs)-1].Kind != "d14-no-new-grant" || obs[len(obs)-1].Result != "void" || verdict(obs) != "INVALID" {
			t.Errorf("marks.tsv %q: %v, %v, want INVALID with d14-no-new-grant void", marked, obs, err)
		}
	}
}

// Once the state went back, a block without a taint or a grant fails the
// run also when its setup is void. When it did not, both may be right.
// Without the pause a grant may be from before the snapshot.
func TestD14FailBesideSetup(t *testing.T) {
	const granted = `dravoip-event {"seq":%d,"realtime":1000000000000,"kind":"authorize-result","data":{"claim":"c1","result":"OK"}}` + "\n"
	epochs, same := `{"kind":"List","items":[{"metadata":{"name":"e1"}}]}`, `{"spec":{"owners":[{"nodeName":"w"}],"blocks":[{"name":"b1"}]},"status":{"generation":3}}`
	for _, tt := range []struct{ variant, file, content, sure, granted string }{
		{"before-grant", "relayepochs-copy.json", epochs, "FAIL", "FAIL"},
		{"before-grant", "node-back", "", "FAIL", "FAIL"},
		{"before-grant", "eo-copy.json", same, "INVALID", "INVALID"},
		{"disk", "relayepochs-copy.json", epochs, "FAIL", "FAIL"},
		{"disk", "node-back", "", "FAIL", "FAIL"},
		{"disk", "eo-copy.json", same, "INVALID", "INVALID"},
		{"disk", "controller-node.txt", "worker-a\nlisted\n", "FAIL", "FAIL"},
		{"disk", "snapshot.json", "{}", "FAIL", "FAIL"},
		{"memory-after-cas", "controller-node.txt", "worker-a\nlisted\n", "FAIL", "FAIL"},
		{"memory-after-cas", "fault-hits.log", "x pause\n", "FAIL", "INVALID"},
		{"memory-after-witness", "fault-hits.log", "x pause\n", "FAIL", "INVALID"},
		{"memory-after-cas", "relay-2.json", "{}", "FAIL", "FAIL"},
		{"memory-after-cas", "eo-copy.json", same, "INVALID", "INVALID"},
		{"memory-after-cas", "snapshot.json", `{"vm":"worker-a","name":"d14","op":"snapshot","state":"shutoff"}`, "INVALID", "INVALID"},
		{"memory-after-cas", "revert.json", `{"vm":"worker-a","name":"other","op":"revert","state":"running"}`, "INVALID", "INVALID"},
		{"memory-after-cas", "revert.json", `{"vm":"worker-a","name":"d14","op":"snapshot","state":"running"}`, "INVALID", "INVALID"},
	} {
		for violation, want := range map[string]string{"none": "INVALID", "no taint": tt.sure, "a new txnID": tt.sure, "a grant": tt.granted} {
			dir := writeD14(t, "")
			if tt.variant != "before-grant" {
				dir = writeLab(t, tt.variant)
			}
			edit(t, dir, tt.file, tt.content)
			switch violation {
			case "no taint":
				edit(t, dir, "slices-watch.json", untainted)
			case "a new txnID":
				edit(t, dir, "eo-after.json", `{"status":{"generation":3,"txnID":"t4"}}`)
			case "a grant":
				log, err := os.ReadFile(filepath.Join(dir, "node-after.log"))
				if err != nil {
					t.Fatal(err)
				}
				edit(t, dir, "node-after.log", string(log)+fmt.Sprintf(granted, strings.Count(string(log), "\n")+1))
			}
			obs, err := D14(dir)
			if err != nil {
				t.Fatalf("%s, %s, %s: %v", tt.variant, tt.file, violation, err)
			}
			if got := verdict(obs); got != want {
				t.Errorf("%s, %s, %s: verdict of %v = %s, want %s", tt.variant, tt.file, violation, obs, got, want)
			}
		}
	}
}
