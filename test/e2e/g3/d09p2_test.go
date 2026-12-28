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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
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

func TestPluginBack(t *testing.T) {
	for _, c := range []struct {
		name string
		log  NodeLog
		want string
	}{
		{"back after 5 s", written(t, yielded...), "holds"},
		{"back after 31 s", written(t, "old 9 unregistered", "new 40 register-result"), "fail"},
		{"a failed registration between", written(t, "old 9 unregistered", `new 14 register-result {"error": "x"}`, "new 40 register-result"), "fail"},
		{"never back", written(t, "old 9 unregistered", "old2 40 stop"), "fail"},
		{"the log ends before", written(t, "old 9 unregistered", "old2 20 stop"), "void"},
		{"never back, a log cut elsewhere", func() NodeLog {
			l := written(t, "old 9 unregistered", "old2 40 stop")
			l.Voids = []string{"cut"}
			return l
		}(), "void"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if o := PluginBack(map[string]NodeLog{"worker-a": c.log}); string(o.Result) != c.want {
				t.Errorf("PluginBack() = %+v, want %s", o, c.want)
			}
		})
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
