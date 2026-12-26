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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// schedulingFile is the record, in a run's directory, of the policy and
// priority each media process's media threads ran with.
const schedulingFile = "lab/scheduling.json"

// Scheduling is how the media threads of a media process ran, read back
// from /proc at start, once it runs, or at end, once its call ended: how
// many threads ran with each policy and priority, such as "SCHED_FIFO 20".
type Scheduling struct {
	Name     string         `json:"name"`
	Process  string         `json:"process"`
	At       string         `json:"at"`
	Policies map[string]int `json:"policies"`
}

// policies are the names sched(7) gives the policy numbers of field 41 of
// /proc/<pid>/task/<tid>/stat.
var policies = []string{"SCHED_OTHER", "SCHED_FIFO", "SCHED_RR", "SCHED_BATCH", "", "SCHED_IDLE", "SCHED_DEADLINE"}

// readScheduling returns how the threads in stats, the stat lines of a
// process's threads, whose name is thread ("" for all) ran. It fails
// unless there is one and each runs a real-time policy at MediaPriority or
// above: pjsua, once it may, puts its conference threads at SCHED_RR 99
// itself.
func readScheduling(name, process, at string, stats []byte, thread string) (Scheduling, error) {
	s := Scheduling{Name: name, Process: process, At: at, Policies: map[string]int{}}
	var bad []string
	for line := range bytes.Lines(stats) {
		open, end := bytes.IndexByte(line, '('), bytes.LastIndexByte(line, ')')
		if open < 0 || end < open {
			return s, fmt.Errorf("%s's %s: a thread's stat has no name: %q", name, process, line)
		}
		comm := string(line[open+1 : end])
		if thread != "" && comm != thread {
			continue
		}
		// Fields 40 and 41, rt_priority and policy, counted from field 3.
		f := strings.Fields(string(line[end+1:]))
		if len(f) < 39 {
			return s, fmt.Errorf("%s's %s: thread %s: short stat %q", name, process, comm, line)
		}
		prio, err1 := strconv.Atoi(f[37])
		pol, err2 := strconv.Atoi(f[38])
		if errors.Join(err1, err2) != nil || pol < 0 || pol >= len(policies) || policies[pol] == "" {
			return s, fmt.Errorf("%s's %s: thread %s: bad stat %q", name, process, comm, line)
		}
		got := fmt.Sprintf("%s %d", policies[pol], prio)
		s.Policies[got]++
		if (pol != 1 && pol != 2) || prio < MediaPriority {
			bad = append(bad, comm+" "+got)
		}
	}
	switch {
	case len(s.Policies) == 0:
		return s, fmt.Errorf("%s's %s has no thread %q", name, process, thread)
	case len(bad) > 0:
		return s, fmt.Errorf("%s's %s does not run real-time at %d or above: %s", name, process, MediaPriority, strings.Join(bad, ", "))
	}
	return s, nil
}

// recordScheduling adds s to the scheduling record of the run in dir.
func recordScheduling(dir string, s Scheduling) error {
	name := filepath.Join(dir, schedulingFile)
	var all []Scheduling
	b, err := os.ReadFile(name)
	if err == nil {
		err = json.Unmarshal(b, &all)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if b, err = json.MarshalIndent(append(all, s), "", "  "); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	return os.WriteFile(name, append(b, '\n'), 0o644)
}

// checkUAScheduling reads back how ua's pjsua, in container name, runs,
// records it as at, start or end, for the run in dir, and fails as
// readScheduling does.
func checkUAScheduling(ctx context.Context, dir string, rt *containers.Runtime, ua, name, at string) error {
	out, err := rt.ExecOutput(ctx, name, "sh", "-c", "cat /proc/$(cat /run/pjsua/pjsua.pid)/task/*/stat")
	if err != nil {
		return fmt.Errorf("%s's pjsua at %s: %w", ua, at, err)
	}
	s, err := readScheduling(ua, "pjsua", at, out, "")
	return errors.Join(err, recordScheduling(dir, s))
}

// checkRelayScheduling is checkUAScheduling at start for relay's
// rtpengine, whose pollers forward the media.
func checkRelayScheduling(ctx context.Context, d Deps, dir, relay string) error {
	vm, pid, err := relayProcess(ctx, d, relay, relay, lab.Namespace)
	var out []byte
	if err == nil {
		out, err = d.vm(ctx, vm.Name, "sh", "-c", fmt.Sprintf("cat /proc/%d/task/*/stat", pid))
	}
	if err != nil {
		return fmt.Errorf("%s's rtpengine: %w", relay, err)
	}
	s, err := readScheduling(relay, "rtpengine", "start", out, "poller")
	return errors.Join(err, recordScheduling(dir, s))
}
