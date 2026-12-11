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

package g0b

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/containers"
)

// statLine is a /proc/<pid>/task/<tid>/stat line of thread comm with
// rt_priority prio and policy policy, fields 40 and 41.
func statLine(tid int, comm string, prio, policy int) string {
	return fmt.Sprintf("%d (%s) S%s %d %d 0 0\n", tid, comm, strings.Repeat(" 0", 36), prio, policy)
}

func TestReadScheduling(t *testing.T) {
	// --scheduling reaches the media players and the pollers, not the main
	// thread.
	rtpengine := statLine(4242, "rtpengine", 0, 0) + statLine(4243, "media player", 20, 1) + statLine(4244, "poller", 20, 1) + statLine(4245, "poller", 20, 1)
	// pjsua with SYS_NICE puts its conference threads at SCHED_RR 99.
	pjsua := statLine(7, "pjsua", 20, 1) + statLine(8, "conf_pool_0", 99, 2)
	for _, tc := range []struct {
		name, stats, thread string
		want                map[string]int
		err                 string
	}{
		{"pollers", rtpengine, "poller", map[string]int{"SCHED_FIFO 20": 2}, ""},
		{"every thread", rtpengine, "", map[string]int{"SCHED_OTHER 0": 1, "SCHED_FIFO 20": 3},
			"does not run real-time at 20 or above: rtpengine SCHED_OTHER 0"},
		{"pjsua", pjsua, "", map[string]int{"SCHED_FIFO 20": 1, "SCHED_RR 99": 1}, ""},
		{"a lower priority", statLine(7, "pjsua", 10, 1), "", map[string]int{"SCHED_FIFO 10": 1}, "pjsua SCHED_FIFO 10"},
		{"no poller", statLine(7, "rtpengine", 0, 0), "poller", map[string]int{}, `has no thread "poller"`},
		{"short stat", "7 (pjsua) S 1 1\n", "", map[string]int{}, "short stat"},
	} {
		got, err := readScheduling("relay-1", "rtpengine", "start", []byte(tc.stats), tc.thread)
		if got.Name != "relay-1" || got.Process != "rtpengine" || got.At != "start" || !maps.Equal(got.Policies, tc.want) ||
			(err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%s: %+v, %v; want %v and an error with %q", tc.name, got, err, tc.want, tc.err)
		}
	}
}

func TestRecordScheduling(t *testing.T) {
	dir := t.TempDir()
	for _, s := range []Scheduling{{Name: "relay-1", Process: "rtpengine", Policies: map[string]int{"SCHED_FIFO 20": 4}},
		{Name: "ua-b", Process: "pjsua", Policies: map[string]int{"SCHED_OTHER 0": 9}}} {
		if err := recordScheduling(dir, s); err != nil {
			t.Fatal(err)
		}
	}
	var got []Scheduling
	b, err := os.ReadFile(filepath.Join(dir, schedulingFile))
	if err == nil {
		err = json.Unmarshal(b, &got)
	}
	if err != nil || len(got) != 2 || got[1].Name != "ua-b" || got[1].Policies["SCHED_OTHER 0"] != 9 {
		t.Errorf("record %s, %v; want both entries in order", b, err)
	}
}

func TestCheckUAScheduling(t *testing.T) {
	for _, policy := range []int{1, 0} {
		var argv []string
		rt := &containers.Runtime{Name: "podman", Cmd: func(_ context.Context, args ...string) ([]byte, []byte, error) {
			argv = args
			return []byte(statLine(1, "pjsua", 20*policy, policy) + statLine(2, "clock", 20*policy, policy)), nil, nil
		}}
		dir := t.TempDir()
		err := checkUAScheduling(t.Context(), dir, rt, "ua-b", "dravoip-g0b-ua-b", "end")
		want := []string{"exec", "dravoip-g0b-ua-b", "sh", "-c", "cat /proc/$(cat /run/pjsua/pjsua.pid)/task/*/stat"}
		b, rerr := os.ReadFile(filepath.Join(dir, schedulingFile))
		if (err == nil) != (policy == 1) || rerr != nil || !strings.Contains(string(b), `"at": "end"`) || !slices.Equal(argv, want) {
			t.Errorf("policy %d: %v, record %v, argv %q; want an error only under SCHED_OTHER, a record and %q", policy, err, rerr, argv, want)
		}
	}
}

// TestStartUA starts a UA as the call step does: the container, its image,
// pjsua's menu prompt and its priority, which it records; a pjsua under
// the default policy fails the step.
func TestStartUA(t *testing.T) {
	const name = "dravoip-g0b-ua-b"
	for _, policy := range []int{1, 0} {
		var steps []string
		rt := &containers.Runtime{Name: "podman", Cmd: func(_ context.Context, args ...string) ([]byte, []byte, error) {
			steps = append(steps, args[0])
			switch {
			case args[0] == "container" && args[1] == "inspect":
				return []byte(strings.TrimPrefix(cfgOld, "sha256:") + "\n"), nil, nil
			case args[0] == "exec" && args[2] == "sh":
				return []byte(statLine(1, "pjsua", 20*policy, policy)), nil, nil
			}
			return nil, nil, nil
		}}
		dir := t.TempDir()
		err := startUA(t.Context(), rt, dir, uaRun{name: "ua-b", spec: containers.Spec{Name: name, Image: "x"}}, cfgOld)
		_, rerr := os.Stat(filepath.Join(dir, schedulingFile))
		if (err == nil) != (policy == 1) || rerr != nil || steps[len(steps)-1] != "exec" {
			t.Errorf("policy %d: %v, record %v, steps %q; want an error only under SCHED_OTHER and a record", policy, err, rerr, steps)
		}
	}
}
