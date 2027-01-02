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
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

const actEpoch = "b180b7b0fd58b69c054765981ccce51a"

// nodePods is a kubectl list of one dra-voip-node Pod; last is the exit
// code of its container's last end, 0 for none.
func nodePods(uid, image string, restarts, last int) string {
	ended := ""
	if last != 0 {
		ended = fmt.Sprintf(`,"lastState":{"terminated":{"exitCode":%d,"reason":"Error"}}`, last)
	}
	return fmt.Sprintf(`{"kind":"List","items":[{"metadata":{"name":"node-%s","uid":%q},"spec":{"containers":[{"name":"node","image":%q}]},`+
		`"status":{"containerStatuses":[{"name":"node","restartCount":%d%s}]}}]}`, uid, uid, image, restarts, ended)
}

// connected is a log line of dra-voip-node: epoch's relay connected at sec.
func connected(epoch string, sec int) string {
	return fmt.Sprintf(`dravoip-event {"seq":1,"process":"p","start":1,"bootID":"b","boottime":1,"realtime":%d000000000,`+
		`"kind":"relay-connected","data":{"claim":"c","epoch":%q}}`+"\n", sec, epoch)
}

// left is a log line of dra-voip-node: block-1 went from Serving to state at sec.
func left(state string, sec int) string {
	return fmt.Sprintf(`dravoip-event {"seq":2,"process":"p","start":1,"bootID":"b","boottime":2,"realtime":%d000000000,`+
		`"kind":"block-state","data":{"block":"block-1","from":"Serving","to":%q}}`+"\n", sec, state)
}

// actRun writes a good run of variant, whose act was at 1020 s.
func actRun(t *testing.T, variant string) string {
	t.Helper()
	r := replacement()
	r.Before = append([]string{"epoch re-1 " + actEpoch}, identity[1:]...)
	r.After = r.Before
	dir := writeD08(t, r, "")
	slices := `{"kind":"List","items":[{"spec":{"devices":[{"name":"block-1","taints":[{"key":"dra.voip/state","value":"Starting"}]}]}}]}`
	files := map[string]string{"variant": variant + "\n", "relay-protocol": "2\n", "node-after.log": "started\n" + connected(actEpoch, 1031),
		endLog:             "started\n" + connected(actEpoch, 1031) + left("Draining", 1070),
		"node-before.json": nodePods("u1", "node:old", 0, 0), "node-after.json": nodePods("u2", "node:old", 0, 0)}
	for _, when := range []string{"before", "after"} {
		files["resourceslices-"+when+".json"] = slices
		files["relayepochs-"+when+".json"] = `{"kind":"List","items":[{"metadata":{"name":"re-1"},"spec":{"epoch":"` + actEpoch + `","block":"block-1"}}]}`
		files["blockquarantines-"+when+".json"] = `{"kind":"List","items":[]}`
	}
	switch variant {
	case "node-sigkill":
		files["node-after.json"] = nodePods("u1", "node:old", 1, 137)
	case "node-upgraded":
		files["node-after.json"] = nodePods("u2", "node:new", 0, 0)
		files["node-image"], files["helm-rc.txt"] = "node:new\n", "0\n"
	case "node-rolled-back":
		files["node-step-1.json"], files["node-step-2.json"] = nodePods("u2", "node:new", 0, 0), nodePods("u3", "node:old", 0, 0)
		files["node-after.json"] = nodePods("u4", "node:new", 0, 0)
		files["node-image"], files["helm-rc.txt"] = "node:new\n", "0\n0\n0\n"
	case "kubelet-restarted", "containerd-restarted":
		files["node-after.json"] = files["node-before.json"]
		files["unit-before.txt"], files["unit-after.txt"] = "aa\n", "bb\n"
	}
	if err := os.Mkdir(filepath.Join(dir, "record"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, s := range files {
		writeFile(t, filepath.Join(dir, name), s)
	}
	return dir
}

// judged is D08's observation of kind of the run in dir, and its verdict.
func judged(t *testing.T, dir, kind string) (g1.Observation, string) {
	t.Helper()
	obs, err := D08(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range obs {
		if string(o.Kind) == kind {
			return o, verdict(obs)
		}
	}
	return g1.Observation{}, verdict(obs)
}

var actVariants = []string{"node-pod-deleted", "node-sigkill", "node-upgraded", "node-rolled-back", "kubelet-restarted", "containerd-restarted"}

func TestD08Act(t *testing.T) {
	t.Parallel()
	quarantine := `{"kind":"List","items":[{"metadata":{"name":"q1"},"spec":{"block":"block-1"}}]}`
	for _, tc := range []struct {
		name, variant string
		files         map[string]string
		kind, want    string // the observation and the run's verdict
	}{
		{"not replaced", "node-pod-deleted", map[string]string{"node-after.json": nodePods("u1", "node:old", 0, 0)}, "d08-precondition", "INVALID"},
		{"not restarted", "node-sigkill", map[string]string{"node-after.json": nodePods("u1", "node:old", 0, 0)}, "d08-precondition", "INVALID"},
		{"ended by itself", "node-sigkill", map[string]string{"node-after.json": nodePods("u1", "node:old", 1, 1)}, "d08-precondition", "INVALID"},
		{"killed before", "node-sigkill", map[string]string{"node-before.json": nodePods("u1", "node:old", 1, 137)}, "d08-precondition", "INVALID"},
		{"out of memory", "node-sigkill", map[string]string{"node-after.json": strings.Replace(nodePods("u1", "node:old", 1, 137), "Error", "OOMKilled", 1)}, "d08-precondition", "INVALID"},
		{"another Pod", "node-sigkill", map[string]string{"node-after.json": nodePods("u2", "node:old", 1, 137)}, "d08-precondition", "INVALID"},
		{"the image it had", "node-upgraded", map[string]string{"node-image": "node:old\n"}, "d08-precondition", "INVALID"},
		{"the unit ran on", "kubelet-restarted", map[string]string{"unit-after.txt": "aa\n"}, "d08-precondition", "INVALID"},
		{"another variant", "rebooted", nil, "d08-precondition", "INVALID"},
		{"helm failed", "node-upgraded", map[string]string{"helm-rc.txt": "1\n"}, "d08-node-upgraded", "FAIL"},
		{"the old image", "node-upgraded", map[string]string{"node-after.json": nodePods("u2", "node:old", 0, 0)}, "d08-node-upgraded", "FAIL"},
		{"the old Pod", "node-upgraded", map[string]string{"node-after.json": nodePods("u1", "node:old", 0, 0)}, "d08-node-upgraded", "FAIL"},
		{"rollback failed", "node-rolled-back", map[string]string{"helm-rc.txt": "0\n1\n0\n"}, "d08-node-upgraded", "FAIL"},
		{"a helm not run", "node-rolled-back", map[string]string{"helm-rc.txt": "0\n0\n"}, "d08-node-upgraded", "INVALID"},
		{"not upgraded first", "node-rolled-back", map[string]string{"node-step-1.json": nodePods("u2", "node:old", 0, 0)}, "d08-node-upgraded", "FAIL"},
		{"not rolled back", "node-rolled-back", map[string]string{"node-step-2.json": nodePods("u3", "node:new", 0, 0)}, "d08-node-upgraded", "FAIL"},
		{"the rollback's Pod", "node-rolled-back", map[string]string{"node-after.json": nodePods("u3", "node:new", 0, 0)}, "d08-node-upgraded", "FAIL"},
		{"a quarantine", "containerd-restarted", map[string]string{"blockquarantines-after.json": quarantine}, "d08-blocks-unchanged", "FAIL"},
		{"no list before", "containerd-restarted", map[string]string{"blockquarantines-before.json": "{}"}, "d08-blocks-unchanged", "INVALID"},
		{"no list before, a quarantine after", "containerd-restarted", map[string]string{"blockquarantines-before.json": "{}", "blockquarantines-after.json": quarantine}, "d08-blocks-unchanged", "INVALID"},
		{"no items after", "node-sigkill", map[string]string{"blockquarantines-after.json": `{"kind":"List","items":null}`}, "d08-blocks-unchanged", "INVALID"},
		{"no Pods after", "node-upgraded", map[string]string{"node-after.json": "{}"}, "d08-node-upgraded", "INVALID"},
		{"no epochs after", "kubelet-restarted", map[string]string{"relayepochs-before.json": `{"kind":"List","items":[]}`, "relayepochs-after.json": "{}"}, "d08-blocks-unchanged", "INVALID"},
		{"no slices before", "node-upgraded", map[string]string{"resourceslices-before.json": "{}", "resourceslices-after.json": `{"kind":"List","items":[]}`}, "d08-blocks-unchanged", "INVALID"},
		{"another epoch", "kubelet-restarted", map[string]string{"relayepochs-after.json": `{"kind":"List","items":[{"metadata":{"name":"re-1"},"spec":{"epoch":"e2"}}]}`}, "d08-blocks-unchanged", "FAIL"},
		{"a device gone", "node-sigkill", map[string]string{"resourceslices-after.json": `{"kind":"List","items":[]}`}, "d08-blocks-unchanged", "FAIL"},
		{"no connection", "node-sigkill", map[string]string{"node-after.log": "started\n"}, "d08-relay-answered", "FAIL"},
		{"another epoch", "node-pod-deleted", map[string]string{"node-after.log": connected(strings.Repeat("0", 32), 1031)}, "d08-relay-answered", "FAIL"},
		{"before the act", "node-upgraded", map[string]string{"node-after.log": connected(actEpoch, 1019)}, "d08-relay-answered", "FAIL"},
		{"report not taken", "node-sigkill", map[string]string{endLog: connected(actEpoch, 1031) + left("Quarantined", 1070)}, "d08-relay-answered", "FAIL"},
		{"report not taken, log cut", "node-sigkill", map[string]string{endLog: connected(actEpoch, 1031) + left("Quarantined", 1070) + "dravoip-ev"}, "d08-relay-answered", "FAIL"},
		{"report taken, log cut", "node-sigkill", map[string]string{endLog: connected(actEpoch, 1031) + left("Draining", 1070) + "dravoip-ev"}, "d08-relay-answered", "INVALID"},
		{"another block drained", "node-sigkill", map[string]string{endLog: connected(actEpoch, 1031) + strings.Replace(left("Draining", 1060), "block-1", "block-2", 1) + strings.Replace(left("Quarantined", 1070), `"seq":2`, `"seq":3`, 1)}, "d08-relay-answered", "FAIL"},
		{"block only began to serve", "node-sigkill", map[string]string{endLog: connected(actEpoch, 1031) + strings.Replace(left("Serving", 1060), `"from":"Serving"`, `"from":"Starting"`, 1)}, "d08-relay-answered", "INVALID"},
		{"no end of the relay", "node-pod-deleted", map[string]string{endLog: connected(actEpoch, 1031)}, "d08-relay-answered", "INVALID"},
		{"drained before the act", "node-pod-deleted", map[string]string{endLog: connected(actEpoch, 1031) + left("Draining", 1019)}, "d08-relay-answered", "INVALID"},
		{"no epoch before", "node-sigkill", map[string]string{"relayepochs-before.json": `{"kind":"List","items":[]}`, "relayepochs-after.json": `{"kind":"List","items":[]}`}, "d08-relay-answered", "INVALID"},
		{"protocol 1", "node-sigkill", map[string]string{"relay-protocol": "1\n", "node-after.log": "started\n"}, "", "PASS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := actRun(t, tc.variant)
			b, err := os.ReadFile(filepath.Join(dir, "marks.tsv"))
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(dir, "marks.tsv"), string(b)+"connect-wait\t1090\n")
			for name, s := range tc.files {
				writeFile(t, filepath.Join(dir, name), s)
			}
			o, got := judged(t, dir, tc.kind)
			if got != tc.want || tc.kind != "" && o.Result == "holds" {
				t.Errorf("%s with %+v, want %s by %s", got, o, tc.want, tc.kind)
			}
			for name, s := range tc.files {
				if s == "{}" && !strings.Contains(fmt.Sprint(o.Reasons), name) {
					t.Errorf("%+v does not name %s", o, name)
				}
			}
		})
	}
}

// relay-c runs on to the run's end, so only its connection counts.
func TestRelayAnsweredRelayC(t *testing.T) {
	a := readAct(actRun(t, "node-sigkill"), nil, g1.Unread{})
	a.End = nil
	for relay, want := range map[string]runjson.JudgmentResult{"": "void", "relay-c": "holds"} {
		if o := RelayAnswered(*a, relay, actEpoch, time.Unix(1020, 0)); o.Result != want {
			t.Errorf("relay %q: %+v, want %s", relay, o, want)
		}
	}
}

// Without the driver's whole wait, which starts at node-ready at 1030 s, a
// relay that is not connected voids.
func TestD08ActShortWait(t *testing.T) {
	for wait, want := range map[string]string{"": "INVALID", "connect-wait\t1089\n": "INVALID", "connect-wait\t1090\n": "FAIL"} {
		dir := actRun(t, "node-sigkill")
		b, err := os.ReadFile(filepath.Join(dir, "marks.tsv"))
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, "marks.tsv"), string(b)+wait)
		writeFile(t, filepath.Join(dir, "node-after.log"), "started\n")
		if o, got := judged(t, dir, "d08-relay-answered"); got != want {
			t.Errorf("after %q: %s with %+v, want %s", wait, got, o, want)
		}
	}
}

// Each file missing, empty or cut voids a good run of each variant, and
// leaves the violation that other files show a FAIL.
func TestD08ActUnread(t *testing.T) {
	t.Parallel()
	for _, variant := range actVariants {
		dir := actRun(t, variant)
		if o, got := judged(t, dir, ""); got != "PASS" {
			t.Fatalf("%s: %s, %+v", variant, got, o)
		}
		files := []string{"variant", "resourceslices-before.json", "resourceslices-after.json",
			"relayepochs-before.json", "relayepochs-after.json", "blockquarantines-before.json", "blockquarantines-after.json"}
		if !strings.HasSuffix(variant, "-restarted") {
			files = append(files, "node-before.json", "node-after.json")
		}
		switch variant {
		case "kubelet-restarted", "containerd-restarted":
			files = append(files, "unit-before.txt", "unit-after.txt")
		case "node-upgraded":
			files = append(files, "node-image", "helm-rc.txt", "node-after.log", endLog, "relay-protocol")
		case "node-rolled-back":
			files = append(files, "node-image", "helm-rc.txt", "node-after.log", endLog, "relay-protocol", "node-step-1.json", "node-step-2.json")
		default:
			files = append(files, "node-after.log", endLog, "relay-protocol")
		}
		for _, name := range files {
			file := filepath.Join(dir, name)
			whole, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for how, cut := range map[string]func(){
				"missing": func() { _ = os.Remove(file) },
				"empty":   func() { writeFile(t, file, "") },
				"cut":     func() { writeFile(t, file, string(whole[:len(whole)/2])) },
			} {
				// Half a word of these is another word, not a cut file.
				if how == "cut" && !strings.HasSuffix(name, ".json") && !strings.HasSuffix(name, ".log") {
					continue
				}
				cut()
				if o, got := judged(t, dir, "d08-precondition"); got != "INVALID" {
					t.Errorf("%s, %s %s: %s, %+v; want INVALID", variant, name, how, got, o)
				}
				if !strings.HasPrefix(name, "blockquarantines") {
					writeFile(t, filepath.Join(dir, "blockquarantines-after.json"), `{"kind":"List","items":[{"metadata":{"name":"q1"},"spec":{"block":"b"}}]}`)
					if o, got := judged(t, dir, "d08-blocks-unchanged"); got != "FAIL" {
						t.Errorf("%s, %s %s, a quarantine: %s, %+v; want FAIL", variant, name, how, got, o)
					}
					writeFile(t, filepath.Join(dir, "blockquarantines-after.json"), `{"kind":"List","items":[]}`)
				}
				writeFile(t, file, string(whole))
			}
		}
	}
}
