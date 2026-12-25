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

	"github.com/thc1006/dra-voip/internal/events"
)

// eventLine is a dra-voip-node event as its log has it.
func eventLine(process string, seq int, at time.Time, kind, data string) string {
	return fmt.Sprintf(`%s{"seq":%d,"process":%q,"realtime":%d,"kind":%q,"data":%s}`, events.Prefix, seq, process, at.UnixNano(), kind, data)
}

// consoleLine is line n of a copy by nodelog.pl.
func consoleLine(n int, text string) string {
	return fmt.Sprintf("g3-nodelog %d %d %s\r\n", n, len(text), text)
}

// console is a serial console's log with a copy by nodelog.pl: a pass at
// from, the log lines, and a pass every 2 s and at to.
func console(from, to time.Time, log ...string) string {
	texts := []string{fmt.Sprintf("read %d", from.Unix())}
	for _, l := range log {
		texts = append(texts, "log u1 0 "+l)
	}
	for at := from.Add(2 * time.Second); at.Before(to); at = at.Add(2 * time.Second) {
		texts = append(texts, fmt.Sprintf("read %d", at.Unix()))
	}
	texts = append(texts, fmt.Sprintf("read %d", to.Unix()))
	s := "worker-a login: \r\n"
	for i, t := range texts {
		s += consoleLine(i+1, t)
	}
	return s
}

func TestNodeLogCovers(t *testing.T) {
	end := t0.Add(time.Minute)
	e1, e2, e3 := eventLine("a", 1, t0, "cas", "{}"), eventLine("a", 2, t0, "cas", "{}"), eventLine("a", 3, t0, "cas", "{}")
	whole := console(t0, end, e1, e2, e3)
	early := func(kind string) string { return eventLine("a", 1, end.Add(-121*time.Second), kind, "{}") }
	b1 := eventLine("b", 1, t0, "cas", "{}")
	// logs is a copy of one Pod's logs after these restarts.
	logs := func(restarts ...int) string {
		texts := []string{fmt.Sprintf("read %d", t0.Unix())}
		for i, r := range restarts {
			texts = append(texts, fmt.Sprintf("log u1 %d %s", r, eventLine("a", i+1, end, "cas", "{}")))
		}
		for at := t0.Add(2 * time.Second); !at.After(end); at = at.Add(2 * time.Second) {
			texts = append(texts, fmt.Sprintf("read %d", at.Unix()))
		}
		var s string
		for i, t := range texts {
			s += consoleLine(i+1, t)
		}
		return s
	}
	for _, tt := range []struct {
		name, console, want string
	}{
		{name: "whole", console: whole},
		{name: "its last line cut", console: whole + "g3-nodelog 6 90 log u1 0 dravoip-ev"},
		{name: "a copy from before", console: console(t0.Add(-time.Hour), t0, e2) + whole},
		{name: "no copy", console: "worker-a login: \r\n", want: "starts at"},
		{name: "an empty file", want: "starts at"},
		{name: "no file", console: "-", want: "starts at"},
		{name: "starts late", console: console(t0.Add(time.Second), end, e1), want: "starts at"},
		{name: "ends 2 s early", console: console(t0, end.Add(-2*time.Second), e1)},
		{name: "ends 3 s early", console: console(t0, end.Add(-3*time.Second), e1), want: "ends at"},
		{name: "started again", console: whole + console(t0.Add(time.Second), end, e1), want: "starts at"},
		{name: "a line short", console: strings.Replace(whole, "g3-nodelog 3 ", "x", 1), want: "line 3 of the copied log came as line 4"},
		{name: "a line cut by the kernel's", console: strings.Replace(whole, `"seq":2`, "[  9.1] eth0: up\r\n"+`"seq":2`, 1), want: "line 3 of the copied log came as line 3"},
		{name: "an event short", console: console(t0, end, e1, e3), want: "event 3"},
		{name: "a process without a stop event", console: console(t0, end, e1, b1), want: "process a wrote no stop event"},
		{name: "a process with one", console: console(t0, end, eventLine("a", 1, t0, "stop", "{}"), b1)},
		{name: "no event", console: console(t0, end), want: "no event by"},
		{name: "an event after the end only", console: console(t0, end, eventLine("a", 1, end.Add(time.Second), "cas", "{}")), want: "no event by"},
		{name: "its last event 121 s before the end", console: console(t0, end, early("cas")), want: "last event by"},
		{name: "another event after the end", console: console(t0, end, early("cas"), eventLine("a", 2, end.Add(time.Second), "cas", "{}")), want: "last event by"},
		{name: "a stop event 121 s before the end", console: console(t0, end, early("stop"))},
		{name: "passes 3 s apart", console: console(t0, t0, e1) + consoleLine(4, fmt.Sprintf("read %d", t0.Unix()+3)), want: "came 3s after"},
		{name: "a pass before the one before it", console: console(t0, t0, e1) + consoleLine(4, fmt.Sprintf("read %d", t0.Unix()-1)), want: "came -1s after"},
		{name: "a pass without a time", console: strings.Replace(whole, fmt.Sprintf("read %d", t0.Unix()+2), fmt.Sprintf("read x%d", (t0.Unix()+2)%1e9), 1), want: "line 5 of the copied log came as line 6"},
		{name: "an event after an unfinished line", console: console(t0, end, e1, "WARN hea2026-01-01T00:00:00Z stdout F "+e2), want: "line 3 of the copied log: not one whole event"},
		{name: "restarts in order", console: logs(0, 1, 2)},
		{name: "from a later restart", console: logs(3, 4)},
		{name: "a copy again from a later restart", console: logs(0) + logs(2)},
		{name: "a restart not copied", console: logs(0, 2), want: "0.log and 2.log of Pod u1 and none between"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "console")
			if tt.console != "-" {
				if err := os.WriteFile(file, []byte(tt.console), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			l, err := readNodeLog(file)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Join(l.covers(t0, end), "; ")
			if (got == "") != (tt.want == "") || !strings.Contains(got, tt.want) {
				t.Errorf("covers() = %q, want %q", got, tt.want)
			}
		})
	}
}

// A copy that is not whole still has the events of the lines that can be
// read.
func TestNodeLogKeeps(t *testing.T) {
	end := t0.Add(time.Minute)
	e1, e2 := eventLine("a", 1, t0, "cas", "{}"), eventLine("a", 2, t0, "cas", "{}")
	for _, tt := range []struct{ name, console, want string }{
		{"a line short before it", strings.Replace(console(t0, end, e1, "INFO x", e2), "g3-nodelog 3 ", "x", 1), "line 3 of the copied log came as line 4"},
		{"after a cut event", console(t0, end, e1, events.Prefix+"{", e2), "line 3 of the copied log: not one whole event"},
		{"after other text", console(t0, end, e1, "WARN hea"+e2), "line 3 of the copied log: not one whole event"},
		{"before other text", console(t0, end, e1, e2+"WARN x"), "line 3 of the copied log: not one whole event"},
		{"after a cut event in its line", console(t0, end, e1, events.Prefix+"{"+e2), "line 3 of the copied log: not one whole event"},
		{"after a line with only the start of an event", console(t0, end, e1, events.Prefix, e2), "line 3 of the copied log: not one whole event"},
		{"after the start of an event", console(t0, end, e1, events.Prefix+e2), "line 3 of the copied log: not one whole event"},
		{"after an event in its line", console(t0, end, e1+e2), "line 2 of the copied log: not one whole event"},
	} {
		file := filepath.Join(t.TempDir(), "console")
		if err := os.WriteFile(file, []byte(tt.console), 0o600); err != nil {
			t.Fatal(err)
		}
		l, err := readNodeLog(file)
		if err != nil || len(l.Events) != 2 || l.Events[1].Seq != 2 || !strings.Contains(strings.Join(l.Voids, "; "), tt.want) {
			t.Errorf("%s: readNodeLog() = %+v, %v; want events 1 and 2, and %q", tt.name, l, err, tt.want)
		}
	}
}
