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
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// written is a log of the events in lines, "PROCESS SECOND KIND [DATA]", by
// the second after boot; the processes number their own.
func written(t *testing.T, lines ...string) NodeLog {
	t.Helper()
	l, seq := NodeLog{}, map[string]uint64{}
	for _, line := range lines {
		e := events.Event{BootID: "b1", Data: json.RawMessage("{}")}
		var second int64
		if _, err := fmt.Sscan(line, &e.Process, &second, &e.Kind); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		if _, data, ok := strings.Cut(line, "{"); ok {
			e.Data = json.RawMessage("{" + data)
		}
		seq[e.Process]++
		e.Seq, e.Boottime, e.Realtime = seq[e.Process], second*int64(time.Second), t0.Add(time.Duration(second)*time.Second).UnixNano()
		l.Events = append(l.Events, e)
	}
	return l
}

// yielded is a worker's log of a handover: old has the lock from 1 s to 10 s,
// starts anew as old2 to wait for it, and new has it from 11 s.
var yielded = []string{"old 1 lock", "old 2 register-result", "old 9 yield", "old 9 unregistered", "old 10 unlock", "old 10 stop",
	"old2 10 self-check", "new 11 lock", "new 14 register-result", "old2 40 stop"}

func TestLockPassed(t *testing.T) {
	lost := written(t, yielded...)
	lost.Events[3].Seq = 7
	for _, c := range []struct {
		name string
		log  NodeLog
		want string
	}{
		{"handed over", written(t, yielded...), "holds"},
		{"given back", written(t, append(yielded[:9:9], "new 20 unlock", "new 20 stop", "old2 21 lock", "old2 23 register-result")...), "holds"},
		{"two holders", written(t, "old 1 lock", "new 11 lock", "old 12 unlock"), "fail"},
		{"two holders in a log cut elsewhere", func() NodeLog {
			l := written(t, "old 1 lock", "new 11 lock", "old 12 unlock")
			l.Voids = []string{"cut"}
			return l
		}(), "fail"},
		{"two holders, both alive", written(t, "old 1 lock", "new 11 lock", "old 12 heartbeat"), "fail"},
		{"two holders, both alive, in a log cut elsewhere", func() NodeLog {
			l := written(t, "old 1 lock", "old 5 heartbeat", "new 11 lock", "old 12 heartbeat")
			l.Voids = []string{"cut"}
			return l
		}(), "fail"},
		{"the unlock lost", func() NodeLog {
			l := written(t, "old 1 lock", "new 11 lock", "old 12 stop")
			l.Events[2].Seq = 3
			return l
		}(), "void"},
		{"the first holder's end not seen", written(t, "old 1 lock", "new 11 lock"), "void"},
		{"an event lost", lost, "void"},
		{"nobody yielded", written(t, "old 1 lock", "old 10 unlock", "old 10 stop", "new 11 lock"), "void"},
		{"nobody took the lock", written(t, "old 1 self-check", "old 9 yield"), "void"},
		{"no log", NodeLog{}, "void"},
	} {
		t.Run(c.name, func(t *testing.T) {
			// The other worker's log holds alone.
			if o := LockPassed(map[string]NodeLog{"worker-a": c.log, "worker-b": written(t, yielded...)}); string(o.Result) != c.want {
				t.Errorf("LockPassed() = %+v, want %s", o, c.want)
			}
		})
	}
}

// kubeletLog is a kubelet journal that starts at second from. Each of lines is
// "SECOND lost", "SECOND unregistered", "SECOND back", "SECOND deleted" or
// "SECOND other", which says nothing of the plugin.
func kubeletLog(t *testing.T, from int64, lines ...string) string {
	t.Helper()
	const driver = `driverName="dra.voip"`
	texts := map[string]string{"lost": `"Connection changed" ` + driver + " connected=false", "back": `"Connection changed" ` + driver + " connected=true",
		"unregistered": `"Unregistered DRA plugin" ` + driver + " numPlugins=0", "deleted": `"Deleted ResourceSlices" ` + driver, "other": `"SyncLoop"`}
	var b strings.Builder
	for _, line := range append([]string{fmt.Sprint(from, " other")}, lines...) {
		var second int64
		var what string
		if _, err := fmt.Sscan(line, &second, &what); err != nil || texts[what] == "" {
			t.Fatalf("%q: %v", line, err)
		}
		fmt.Fprintf(&b, "%s worker kubelet[834]: I1230 dra_plugin_manager.go:147] %s\n", time.Unix(second, 0).UTC().Format("2006-01-02T15:04:05.000000-07:00"), texts[what])
	}
	return b.String()
}

func TestPluginBack(t *testing.T) {
	good := kubeletLog(t, 1010, "1023 lost", "1024 unregistered", "1028 back", "1065 other")
	for _, c := range []struct{ name, journal, want string }{
		{"back after 5 s", good, "holds"},
		{"back after 29 s", kubeletLog(t, 1010, "1023 lost", "1052 back", "1065 other"), "holds"},
		{"back after 30 s", kubeletLog(t, 1010, "1023 lost", "1053 back", "1065 other"), "fail"},
		{"killed, unregistered after 45 s", kubeletLog(t, 1010, "1021 lost", "1066 unregistered", "1067 back", "1070 other"), "fail"},
		{"killed, back after 3 s", kubeletLog(t, 1010, "1021 lost", "1024 back", "1065 other"), "holds"},
		{"slices deleted", kubeletLog(t, 1010, "1023 lost", "1028 back", "1040 deleted", "1065 other"), "fail"},
		{"never back", kubeletLog(t, 1010, "1023 lost", "1065 other"), "fail"},
		{"never back, a journal from after the start", kubeletLog(t, 1022, "1023 lost", "1065 other"), "fail"},
		{"the journal ends before", kubeletLog(t, 1010, "1044 lost", "1065 other"), "void"},
		{"away for long before the rollout", kubeletLog(t, 900, "910 lost", "941 deleted", "950 back", "1023 lost", "1028 back", "1065 other"), "holds"},
		{"away only before the rollout", kubeletLog(t, 900, "910 lost", "920 back", "1065 other"), "void"},
		{"never went", kubeletLog(t, 1010, "1065 other"), "void"},
		{"from after the start", kubeletLog(t, 1021, "1023 lost", "1028 back", "1065 other"), "void"},
		{"to before the end", kubeletLog(t, 1010, "1023 lost", "1028 back", "1042 other"), "void"},
		{"last line cut", strings.TrimSuffix(good, "\n"), "void"},
		{"empty", "", "void"},
	} {
		// The other worker's journal holds alone.
		records := map[string]g1.PluginRecord{"worker-a": g1.ReadPlugin(c.journal), "worker-b": g1.ReadPlugin(good)}
		if o := PluginBack(records, time.Unix(1020, 0), time.Unix(1045, 0)); string(o.Result) != c.want {
			t.Errorf("%s: PluginBack() = %+v, want %s", c.name, o, c.want)
		}
	}
}

// Two Pods' processes that run at the end of a copy make it no less whole.
func TestReadNodeLogs(t *testing.T) {
	s := consoleLine(1, "log u1 0 "+eventLine("old", 1, t0, "lock", "{}")) + consoleLine(2, "log u2 0 "+eventLine("new", 1, t0, "self-check", "{}")) +
		consoleLine(3, fmt.Sprintf("read %d", t0.Unix()))
	file := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(file, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := readNodeLogs(file)
	if err != nil || len(l.Voids) > 0 || len(l.Events) != 2 {
		t.Errorf("readNodeLogs() = %+v, %v; want both events and no voids", l, err)
	}
	if l, err := readNodeLog(file); err != nil || len(l.Voids) != 1 {
		t.Errorf("readNodeLog() has voids %q, %v; want one", l.Voids, err)
	}
}

// rolled is a Pod of dra-voip-node on worker, named after uid.
func rolled(worker, uid string, ready corev1.ConditionStatus, restarts int32) corev1.Pod {
	return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "node-" + uid, UID: types.UID(uid)}, Spec: corev1.PodSpec{NodeName: worker},
		Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: ready}},
			ContainerStatuses: []corev1.ContainerStatus{{Name: "node", RestartCount: restarts}}}}
}

// rolledOut has the files of d09p2lab.sh for a rollout from 20 s to 45 s
// into replacement's call, whose Pods new-a and new-b took each worker over.
func rolledOut(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{"call-a/run.json": string(wholeRun(t, replacement().Call)),
		"marks.tsv":           "rollout\t1020\nrollout-done\t1045\nidentity-after\t1046\n",
		"identity-before.txt": strings.Join(identity, "\n") + "\n", "identity-after.txt": strings.Join(identity, "\n") + "\n",
		"node-pods-before.json": podList(t, rolled("worker-a", "old-a", "True", 0), rolled("worker-b", "old-b", "True", 0)),
		"node-pods-after.json":  podList(t, rolled("worker-a", "new-a", "True", 0), rolled("worker-b", "new-b", "True", 0))}
	files["image-nodes.txt"], files["nodes-whole"] = "worker-a\nworker-b\n", ""
	for _, w := range []string{"worker-a", "worker-b"} {
		n := nodeSeen().Nodes[0]
		n.Name = w
		b, err := json.Marshal(map[string]any{"type": "ADDED", "object": n})
		if err != nil {
			t.Fatal(err)
		}
		files["nodes-watch.json"] += string(b) + "\n"
		files["node-log-"+w+".txt"] = copied(t, yielded...)
		files["kubelet-"+w+".log"] = kubeletLog(t, 1010, "1023 lost", "1023 unregistered", "1028 back", "1065 other")
	}
	return files
}

func podList(t *testing.T, pods ...corev1.Pod) string {
	t.Helper()
	b, err := json.Marshal(corev1.PodList{TypeMeta: metav1.TypeMeta{Kind: "PodList"}, Items: pods})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// copied is nodelog.pl's copy of written's events, whose second 1 is 1015,
// from 1010 to 1065.
func copied(t *testing.T, lines ...string) string {
	t.Helper()
	return copiedTo(t, 1065, lines...)
}

// copiedTo is copied with the copy going on to second end.
func copiedTo(t *testing.T, end int64, lines ...string) string {
	t.Helper()
	var log []string
	for _, e := range written(t, lines...).Events {
		e.Realtime = time.Unix(1014, 0).UnixNano() + e.Boottime
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		log = append(log, events.Prefix+string(b))
	}
	return console(time.Unix(1010, 0), time.Unix(end, 0), log...)
}

func TestD09P2(t *testing.T) {
	t.Parallel()
	const notDone = "rollout\t1020\nrollout-not-done\t1620\nidentity-after\t1621\n"
	waiting := podList(t, rolled("worker-a", "new-a", "False", 0), rolled("worker-b", "old-b", "True", 0))
	lostRTP := replacement().Call
	lostRTP.Directions[0].Loss.EndToEnd.Lost = 3
	changed := strings.Replace(strings.Join(identity, "\n")+"\n", "rtpengine 101", "rtpengine 202", 1)
	twoHolders := copied(t, "old 1 lock", "new 11 lock", "old 12 unlock")
	bothAlive := copied(t, "old 1 lock", "new 11 lock", "old 12 heartbeat", "old 45 heartbeat")
	latePass := strings.Replace(bothAlive, "read 1050\r", "read 1058\r", 1)
	restarted := copied(t, "old 1 lock", "old 2 register-result", "old 9 unregistered", "old 10 unlock", "old 10 stop", "new 11 lock", "new 14 register-result")
	killed := kubeletLog(t, 1010, "1021 lost", "1051 deleted", "1060 unregistered", "1061 back", "1065 other")
	// whole goes on past the end of a rollout that was not done.
	whole := func(files map[string]string) map[string]string {
		for _, w := range []string{"worker-a", "worker-b"} {
			files["node-log-"+w+".txt"] = copiedTo(t, 1625, append(slices.Clone(yielded), "new 590 heartbeat")...)
			files["kubelet-"+w+".log"] += kubeletLog(t, 1625)
		}
		return files
	}
	for _, c := range []struct {
		name   string
		change map[string]string // of rolledOut's files
		late   bool              // the logs go on to the end of the wait
		want   string
	}{
		{name: "both Pods replaced", want: "PASS"},
		{name: "the call lost packets", change: map[string]string{"call-a/run.json": string(wholeRun(t, lostRTP))}, want: "FAIL"},
		{name: "relay-a changed", change: map[string]string{"identity-after.txt": changed}, want: "FAIL"},
		{name: "relay-a changed, no call", change: map[string]string{"identity-after.txt": changed, "call-a/run.json": absent}, want: "FAIL"},
		{name: "two holders", change: map[string]string{"node-log-worker-b.txt": twoHolders}, want: "FAIL"},
		{name: "two holders, no marks", change: map[string]string{"node-log-worker-b.txt": twoHolders, "marks.tsv": absent}, want: "FAIL"},
		{name: "two holders, both alive", change: map[string]string{"node-log-worker-b.txt": bothAlive}, want: "FAIL"},
		{name: "two holders, both alive, no marks", change: map[string]string{"node-log-worker-b.txt": bothAlive, "marks.tsv": absent}, want: "FAIL"},
		{name: "two holders, both alive, a late pass", change: map[string]string{"node-log-worker-b.txt": latePass}, want: "FAIL"},
		{name: "a late pass", change: map[string]string{"node-log-worker-b.txt": strings.Replace(copied(t, yielded...), "read 1050\r", "read 1058\r", 1)}, want: "INVALID"},
		{name: "two holders, rolled after the call", change: map[string]string{"node-log-worker-b.txt": twoHolders,
			"marks.tsv": "rollout\t1020\nrollout-done\t1064\nidentity-after\t1065\n"}, want: "FAIL"},
		{name: "a plugin killed and back after 40 s", change: map[string]string{"kubelet-worker-b.log": killed}, want: "FAIL"},
		{name: "a plugin killed and back after 40 s, no marks", change: map[string]string{"kubelet-worker-b.log": killed, "marks.tsv": absent}, want: "FAIL"},
		{name: "a plugin killed and back after 40 s, the other journal cut", change: map[string]string{"kubelet-worker-b.log": killed,
			"kubelet-worker-a.log": killed[:60]}, want: "FAIL"},
		{name: "a new Pod restarted", change: map[string]string{
			"node-pods-after.json": podList(t, rolled("worker-a", "new-a", "True", 1), rolled("worker-b", "new-b", "True", 0))}, want: "FAIL"},
		{name: "a new Pod restarted, no marks", change: map[string]string{"marks.tsv": absent,
			"node-pods-after.json": podList(t, rolled("worker-a", "new-a", "True", 1), rolled("worker-b", "new-b", "True", 0))}, want: "FAIL"},
		{name: "never Ready", change: map[string]string{"marks.tsv": notDone, "node-pods-after.json": waiting}, late: true, want: "FAIL"},
		{name: "one Pod never replaced", change: map[string]string{"marks.tsv": notDone,
			"node-pods-after.json": podList(t, rolled("worker-a", "new-a", "True", 0), rolled("worker-b", "old-b", "True", 0))}, late: true, want: "FAIL"},
		{name: "both replaced, one never Ready", change: map[string]string{"marks.tsv": notDone,
			"node-pods-after.json": podList(t, rolled("worker-a", "new-a", "True", 0), rolled("worker-b", "new-b", "False", 0))}, late: true, want: "FAIL"},
		{name: "a node log that ends before the rollout", change: map[string]string{"node-log-worker-b.txt": console(time.Unix(1010, 0), time.Unix(1040, 0),
			eventLine("old", 1, time.Unix(1015, 0), "lock", "{}"))}, want: "INVALID"},
		{name: "never Ready, the watch of the Nodes cut", change: map[string]string{"marks.tsv": notDone, "node-pods-after.json": waiting, "nodes-whole": absent},
			late: true, want: "INVALID"},
		{name: "never Ready, a wait cut short", change: map[string]string{"marks.tsv": strings.Replace(notDone, "1620", "1040", 1), "node-pods-after.json": waiting}, want: "INVALID"},
		{name: "not done in time, both Pods Ready after", change: map[string]string{"marks.tsv": notDone}, late: true, want: "INVALID"},
		{name: "no Pod yielded", change: map[string]string{"node-log-worker-a.txt": restarted, "node-log-worker-b.txt": restarted}, want: "INVALID"},
		{name: "rolled after the call", change: map[string]string{"marks.tsv": "rollout\t1020\nrollout-done\t1064\nidentity-after\t1065\n"}, want: "INVALID"},
		{name: "one Pod before", change: map[string]string{"node-pods-before.json": podList(t, rolled("worker-a", "old-a", "True", 0))}, want: "INVALID"},
	} {
		t.Run(c.name, func(t *testing.T) {
			files := rolledOut(t)
			if c.late {
				files = whole(files)
			}
			maps.Copy(files, c.change)
			judgeD09P2(t, files, c.want)
		})
	}
	// Each file missing, empty and cut.
	for _, f := range []string{"call-a/run.json", "marks.tsv", "identity-before.txt", "identity-after.txt", "node-pods-before.json", "node-pods-after.json",
		"node-log-worker-a.txt", "node-log-worker-b.txt", "kubelet-worker-a.log", "kubelet-worker-b.log"} {
		for name, cut := range map[string]func(string) string{"missing": func(string) string { return absent }, "empty": func(string) string { return "" },
			"cut": func(s string) string { return s[:len(s)/2] }} {
			t.Run(f+" "+name, func(t *testing.T) {
				files := rolledOut(t)
				files[f] = cut(files[f])
				judgeD09P2(t, files, "INVALID")
			})
		}
	}
}

// absent stands for a file that a run did not leave.
const absent = "absent"

// judgeD09P2 checks the verdict of a run that left files.
func judgeD09P2(t *testing.T, files map[string]string, want string) {
	t.Helper()
	dir := t.TempDir()
	for name, s := range files {
		if s == absent {
			continue
		}
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	obs, err := D09P2(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := verdict(obs); got != want {
		t.Errorf("D09P2() = %s %+v, want %s", got, obs, want)
	}
}
