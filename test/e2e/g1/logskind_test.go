//go:build e2e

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

package g1

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/test/e2e/kind"
)

// kubectl and the container runtime of TestLogs: the Pod is in the file
// pod when it is listed and in the file again after its log was read.
const (
	logsKubectl = `#!/bin/sh
d=$(dirname "$0")
case "$*" in
*"get pods -A -o json")
  [ ! -e "$d/no-pods" ] && echo "{\"items\": [$(cat "$d/pod")]}" ;;
*"get -o json -n dra-voip-system pods") echo "{\"items\": [$(cat "$d/pod")]}" ;;
*" --previous") [ ! -e "$d/unknown" ] && cat "$d/previous" ;;
*" --all-containers")
  if [ -e "$d/fails" ]; then cat "$d/log"; exit 1; fi
  if [ -e "$d/unknown" ]; then
    rm "$d/unknown"
    echo "Error from server (NotFound): the server could not find the requested resource ( pods/log node-a)" >&2
    exit 1
  fi
  cat "$d/log" ;;
*"get -o json -n dra-voip-system pod node-a") cat "$d/again" ;;
*"get -o json -n dra-voip-system daemonset dra-voip-node")
  [ ! -e "$d/no-daemonset" ] || exit 1
  echo '{"metadata": {"annotations": {"deprecated.daemonset.template.generation": "2"}}}' ;;
*) echo "unexpected: $*" >&2; exit 1 ;;
esac
`
	logsPod = `{"metadata": {"namespace": "dra-voip-system", "name": "node-a", "uid": "u1",
"labels": {"app.kubernetes.io/name": "dra-voip-node", "pod-template-generation": "2"}},
"spec": {"nodeName": "a"}, "status": {"containerStatuses": [{"name": "node", "restartCount": %d, "state": {"running": {}}}]}}`
	logsPrevious = `dravoip-event {"seq":1,"process":"p1"}` + "\n"
	logsLog      = `dravoip-event {"seq":1,"process":"p2"}` + "\n"
)

// logsRun returns a run whose cluster is logsKubectl, and the directory of
// its files, which holds files.
func logsRun(t *testing.T, files map[string]string) (*caseRun, string) {
	t.Helper()
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	k := fakeKubectl(t, logsKubectl)
	dir := k.c.Dir
	k.c = &kind.Cluster{Root: root, Dir: dir}
	k.r, k.dir = &VariantRun{}, t.TempDir()
	for name, s := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return k, dir
}

func TestLogs(t *testing.T) {
	first, second := fmt.Sprintf(logsPod, 0), fmt.Sprintf(logsPod, 1)
	for _, tc := range []struct {
		name, pod, previous, log, again string
		processes                       string // of the record's events
		lost                            string
		first                           types.UID // the first Pod seen, u1 without one
	}{
		{"no restart", first, "", logsLog, first, "p2", "", ""},
		{"a restart before", second, logsPrevious, logsLog, second, "p1 p2", "", ""},
		{"killed while it wrote, then a restart", second, logsPrevious + "dravoip-ev", logsLog, second, "p2", "restarted 1 times, and 0 logs", ""},
		{"killed while it wrote", first, "", logsLog + "dravoip-ev", first, "p2", "without a newline", ""},
		{"a restart during the read", first, "", logsLog, second, "p2", "restarted 1 times, and 0 logs", ""},
		{"the Pod gone after the read", first, "", logsLog, "", "p2", "was not read again", ""},
		{"a log that kubelet read in part", first, "", logsLog + "failed to open log file", first, "p2", "without a newline", ""},
		{"another Pod at first", first, "", logsLog, first, "p2", "the Pod u0 of dra-voip-node on a is gone", "u0"},
	} {
		k, _ := logsRun(t, map[string]string{"pod": tc.pod, "previous": tc.previous, "log": tc.log, "again": tc.again})
		k.first.see(corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: cmp.Or(tc.first, "u1"), Labels: map[string]string{"pod-template-generation": "2"}},
			Spec: corev1.PodSpec{NodeName: "a"}})
		var processes []string
		for _, e := range k.logs()["a"] {
			processes = append(processes, e.Process)
		}
		f := &runFiles{dir: k.dir}
		var filed []string
		for _, e := range f.record("dra-voip-node-a") {
			filed = append(filed, e.Process)
		}
		if f.err != nil || !slices.Equal(filed, processes) {
			t.Errorf("%s: the file has events of %q, %v; want %q", tc.name, filed, f.err, processes)
		}
		lost := strings.Join(k.lostLogs, "; ")
		if got := strings.Join(processes, " "); got != tc.processes || (lost == "") != (tc.lost == "") || !strings.Contains(lost, tc.lost) {
			t.Errorf("%s: events of %q, lost %q; want %q, %q", tc.name, got, lost, tc.processes, tc.lost)
		}
	}
}

// Without an answer of the cluster the logs that were read are kept, and
// the run is void.
func TestLogsUnread(t *testing.T) {
	pod := fmt.Sprintf(logsPod, 0)
	for _, tc := range []struct {
		name, fault, lost string
	}{
		{"previous-logs.sh fails", "no-pods", "the logs of ended containers"},
		{"kubectl logs fails after a part", "fails", "no log of container node of Pod node-a was read"},
		{"the DaemonSet not read", "no-daemonset", "DaemonSet dra-voip-node was not read"},
	} {
		k, _ := logsRun(t, map[string]string{"pod": pod, "log": logsLog, "again": pod, tc.fault: ""})
		k.logs()
		if b, err := os.ReadFile(filepath.Join(k.dir, "logs", "dra-voip-node-a.log")); err != nil || string(b) != logsLog {
			t.Errorf("%s: dra-voip-node-a.log holds %q, %v", tc.name, b, err)
		}
		if lost := strings.Join(k.lostLogs, "; "); !strings.Contains(lost, tc.lost) {
			t.Errorf("%s: lost %q, want %q", tc.name, lost, tc.lost)
		}
	}
}

// TestSaveLogs saves the logs again after a judge read them.
func TestSaveLogs(t *testing.T) {
	pod, later := fmt.Sprintf(logsPod, 0), logsLog+`dravoip-event {"seq":2,"process":"p2"}`+"\n"
	k, dir := logsRun(t, map[string]string{"pod": pod, "log": logsLog, "again": pod})
	k.logs()
	if err := os.WriteFile(filepath.Join(dir, "log"), []byte(later), 0o600); err != nil {
		t.Fatal(err)
	}
	k.logsAs("end-")
	for name, want := range map[string]string{"dra-voip-node-a": logsLog, "end-dra-voip-node-a": later} {
		if b, err := os.ReadFile(filepath.Join(k.dir, "logs", name+".log")); err != nil || string(b) != want {
			t.Errorf("%s.log holds %q, %v, want %q", name, b, err, want)
		}
	}
	// The third is logs/previous/restarts.txt.
	if len(k.r.Files) != 3 {
		t.Errorf("run.json lists %d files, want 3", len(k.r.Files))
	}
}

// A read that a judge took loses the run when it lacks events, any other
// one only when the last read of the Pod lacks them too.
func TestLogsAgain(t *testing.T) {
	pod, cut := fmt.Sprintf(logsPod, 0), logsLog+"failed to open log file"
	for _, tc := range []struct {
		name, first, last string
		judged            bool
		lost              string
	}{
		{"cut, then whole", cut, logsLog, false, ""},
		{"a judged record cut, then whole", cut, logsLog, true, "without a newline"},
		{"whole, then cut", logsLog, cut, false, "without a newline"},
	} {
		k, dir := logsRun(t, map[string]string{"pod": pod, "log": tc.first, "again": pod})
		if tc.judged {
			k.logs()
		} else {
			k.saveLogs("")
		}
		if err := os.WriteFile(filepath.Join(dir, "log"), []byte(tc.last), 0o600); err != nil {
			t.Fatal(err)
		}
		k.logsAs("end-")
		if lost := strings.Join(k.lostLogs, "; "); (lost == "") != (tc.lost == "") || !strings.Contains(lost, tc.lost) {
			t.Errorf("%s: lost %q, want %q", tc.name, lost, tc.lost)
		}
	}
}

// The API may show no restart yet at the read that a judge took.
func TestLogsRestartShownLate(t *testing.T) {
	const before, after = "2026-01-01T00:00:00Z", "2100-01-01T00:00:00Z"
	for _, tc := range []struct {
		name  string
		shown int // the restarts at the judge's read
		ended string
		later string // metadata that the Pod has at the next read
		lost  bool
	}{
		{"a restart before the judge's read", 0, before, "", true},
		{"a restart before the judge's read, the Pod being deleted then", 0, before, `"deletionTimestamp": "2026-01-01T00:01:00Z", `, true},
		{"a restart after the judge's read", 0, after, "", false},
		{"a restart that the judge's read had", 1, before, "", false},
	} {
		pod := func(restarts int) string {
			return strings.Replace(fmt.Sprintf(logsPod, restarts), `"state"`, `"lastState": {"terminated": {"finishedAt": "`+tc.ended+`"}}, "state"`, 1)
		}
		k, dir := logsRun(t, map[string]string{"pod": pod(tc.shown), "log": logsLog, "again": pod(tc.shown), "previous": logsPrevious})
		k.logs()
		for _, name := range []string{"pod", "again"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Replace(pod(1), `"uid"`, tc.later+`"uid"`, 1)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		k.logs()
		if why := strings.Join(k.lostLogs, "; "); (why != "") != tc.lost || tc.lost && !strings.Contains(why, "before a judge's read of its log") {
			t.Errorf("%s: lost %q, want lost %t", tc.name, why, tc.lost)
		}
	}
}

// A kubelet that just restarted does not know its Pods yet, nor the
// containers that ended before.
func TestLogsKubeletRestarted(t *testing.T) {
	for restarts, want := range []int{1, 2} {
		pod := fmt.Sprintf(logsPod, restarts)
		k, _ := logsRun(t, map[string]string{"pod": pod, "previous": logsPrevious, "log": logsLog, "again": pod, "unknown": ""})
		if n := len(k.logs()["a"]); n != want || len(k.lostLogs) > 0 {
			t.Errorf("%d restarts: %d events, lost %q; want %d", restarts, n, k.lostLogs, want)
		}
	}
}
