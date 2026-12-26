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
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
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

// console is a serial console's log with a copy by nodelog.pl: the log
// lines, which its first pass read, the end of that pass, which began at
// from, and a pass every 2 s and at to.
func console(from, to time.Time, log ...string) string {
	var texts []string
	for _, l := range log {
		texts = append(texts, "log u1 0 "+l)
	}
	texts = append(texts, fmt.Sprintf("read %d", from.Unix()))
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

// podLogs is the log directory dir of a dra-voip-node container, which
// nodelog.pl copies to out. ended gets the script's error when it ends.
type podLogs struct {
	pods, dir, out string
	ended          chan error
}

// newPodLogs has a 0.log that holds first.
func newPodLogs(t *testing.T, first string) podLogs {
	t.Helper()
	l := podLogs{pods: t.TempDir(), out: filepath.Join(t.TempDir(), "console"), ended: make(chan error, 1)}
	l.dir = filepath.Join(l.pods, "dra-voip-system_dra-voip-node-x_u1", "node")
	if err := os.MkdirAll(l.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	l.add(t, "0.log", first)
	if err := os.WriteFile(l.out, []byte("worker-a login: "), 0o600); err != nil {
		t.Fatal(err)
	}
	return l
}

// start runs nodelog.pl until the test ends.
func (l podLogs) start(t *testing.T) {
	t.Helper()
	cmd := exec.Command("perl", "nodelog.pl", l.pods, l.out)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { l.ended <- cmd.Wait(); close(done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
}

// add writes cri to the end of the log name.
func (l podLogs) add(t *testing.T, name, cri string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(l.dir, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(cri)
	if cerr := f.Close(); err != nil || cerr != nil {
		t.Fatal(err, cerr)
	}
}

// wait reads the copy until want is true of it.
func (l podLogs) wait(t *testing.T, want func(NodeLog) bool) NodeLog {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) { //nolint:forbidigo // poll interval
		got, err := readNodeLog(l.out)
		if err == nil && want(got) {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("not on the console in 20 s: %+v, %v", got, err)
		}
	}
}

func has(process string, seq uint64) func(NodeLog) bool {
	return func(l NodeLog) bool {
		return slices.ContainsFunc(l.Events, func(e events.Event) bool { return e.Process == process && e.Seq == seq })
	}
}

// criLine is an event of a container's log in the CRI's format.
func criLine(process string, seq int, kind string) string {
	return "T stdout F " + eventLine(process, seq, t0, kind, "{}") + "\n"
}

// nodelog.pl copies each container's log from its start, joins the parts
// of a line, and goes on with a log that was renamed or removed.
func TestNodeLogCopy(t *testing.T) {
	l := newPodLogs(t, criLine("a", 1, "cas"))
	l.start(t)
	l.wait(t, has("a", 1))
	line := eventLine("a", 2, t0, "cas", "{}")
	l.add(t, "0.log", "T stdout P "+line[:20]+"\nT stderr F WARN x\nT stdout F "+line[20:]+"\n")
	l.wait(t, has("a", 2))
	log := filepath.Join(l.dir, "0.log")
	if err := os.Rename(log, log+".1"); err != nil {
		t.Fatal(err)
	}
	l.add(t, "0.log.1", criLine("a", 3, "stop"))
	l.add(t, "0.log", criLine("b", 1, "cas"))
	l.wait(t, has("a", 3))
	l.wait(t, has("b", 1))
	f, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err := os.RemoveAll(l.pods); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(criLine("b", 2, "cas")); err != nil {
		t.Fatal(err)
	}
	if got := l.wait(t, has("b", 2)); len(got.Events) != 5 || len(got.Voids) != 0 || got.From.IsZero() || got.To.Before(got.From) || got.To.After(time.Now()) {
		t.Errorf("readNodeLog() = %+v; want five events in a whole copy", got)
	}
}

// The time of a pass is from before it read the logs, also when the
// console takes its lines slowly.
func TestNodeLogCopyTime(t *testing.T) {
	// More than a FIFO holds.
	l := newPodLogs(t, strings.Repeat(criLine("a", 1, "cas"), 1000))
	if err := errors.Join(os.Remove(l.out), syscall.Mkfifo(l.out, 0o600)); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(l.out, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	l.start(t)
	s := bufio.NewScanner(f)
	for s.Scan() && !strings.HasPrefix(s.Text(), "g3-nodelog 1 ") {
	}
	first := time.Now().Unix()
	time.Sleep(2100 * time.Millisecond) //nolint:forbidigo // a slow console
	for s.Scan() {
		if _, at, ok := strings.Cut(s.Text(), " read "); ok {
			if sec, err := strconv.ParseInt(at, 10, 64); err != nil || sec > first {
				t.Errorf("the pass is at %s, %v; want at most %d, when its first line came", at, err, first)
			}
			return
		}
	}
	t.Error(s.Err())
}

// Each line on the console has the restart count from its log's name.
func TestNodeLogCopyRestarts(t *testing.T) {
	l := newPodLogs(t, criLine("a", 1, "stop"))
	l.add(t, "2.log", criLine("b", 1, "cas"))
	l.start(t)
	if got := l.wait(t, has("b", 1)); !slices.Equal(got.Voids, []string{"the copy has 0.log and 2.log of Pod u1 and none between"}) {
		t.Errorf("readNodeLog() = %+v; want 1.log named only", got)
	}
}

// nodelog.pl writes no time of a pass while a log ends in the middle of a
// line, and goes on once the line is whole.
func TestNodeLogCopyWaits(t *testing.T) {
	line := eventLine("a", 2, t0, "authorize-result", `{"result":"OK"}`)
	for name, parts := range map[string][2]string{
		"half a line":       {"T stdout F " + line[:30], line[30:] + "\n"},
		"a part of a line":  {"T stdout P " + line[:30] + "\n", "T stdout F " + line[30:] + "\n"},
		"a part of another": {"T stderr P WARN\n", "T stderr F x\nT stdout F " + line + "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newPodLogs(t, criLine("a", 1, "cas")+parts[0])
			l.start(t)
			l.wait(t, has("a", 1))
			time.Sleep(time.Second) //nolint:forbidigo // time for five passes
			if got, err := readNodeLog(l.out); err != nil || !got.To.IsZero() {
				t.Errorf("readNodeLog() = %+v, %v; want no pass yet", got, err)
			}
			l.add(t, "0.log", parts[1])
			l.wait(t, func(got NodeLog) bool { return has("a", 2)(got) && !got.To.IsZero() })
		})
	}
}

// nodelog.pl ends without the time of a pass in which it could not read
// all of a log, so that its copy does not cover that pass.
func TestNodeLogCopyEnds(t *testing.T) {
	add := func(cri string) func(string) error {
		return func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "0.log"), []byte(criLine("a", 1, "cas")+cri+criLine("a", 2, "cas")), 0o600)
		}
	}
	for _, tt := range []struct {
		name    string
		running bool // change comes after event 1 was copied
		change  func(dir string) error
	}{
		{name: "an unfinished line", change: add("T std")},
		{name: "an empty line", change: add("\n")},
		{name: "a log without a number", change: func(dir string) error { return os.WriteFile(filepath.Join(dir, "x.log"), nil, 0o600) }},
		{name: "a directory", change: func(dir string) error { return os.Mkdir(filepath.Join(dir, "1.log"), 0o755) }},
		{name: "a log it cannot open", change: func(dir string) error { return os.Symlink("1.log", filepath.Join(dir, "1.log")) }},
		{name: "a new log it cannot open", running: true, change: func(dir string) error {
			log := filepath.Join(dir, "0.log")
			return errors.Join(os.Rename(log, log+".1"), os.Symlink("0.log", log))
		}},
		{name: "a log cut short", running: true, change: func(dir string) error { return os.Truncate(filepath.Join(dir, "0.log"), 0) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			l := newPodLogs(t, criLine("a", 1, "cas"))
			if tt.running {
				l.start(t)
				l.wait(t, has("a", 1))
			}
			if err := tt.change(l.dir); err != nil {
				t.Fatal(err)
			}
			if !tt.running {
				l.start(t)
			}
			select {
			case err := <-l.ended:
				if err == nil {
					t.Error("nodelog.pl ended without an error")
				}
			case <-time.After(20 * time.Second):
				t.Error("nodelog.pl still runs after 20 s")
			}
			if got, err := readNodeLog(l.out); err != nil || !tt.running && !got.To.IsZero() {
				t.Errorf("readNodeLog() = %+v, %v; want no pass", got, err)
			}
		})
	}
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
		{name: "a line cut by the kernel's", console: strings.Replace(whole, `"seq":2`, "[  9.1] eth0: up\r\n"+`"seq":2`, 1), want: "line 2 of the copied log came as line 2"},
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
		{name: "an event after an unfinished line", console: console(t0, end, e1, "WARN hea2026-01-01T00:00:00Z stdout F "+e2), want: "line 2 of the copied log: not one whole event"},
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
	e1, e2, e3 := eventLine("a", 1, t0, "cas", "{}"), eventLine("a", 2, t0, "cas", "{}"), eventLine("a", 3, t0, "cas", "{}")
	for _, tt := range []struct{ name, console, want string }{
		{"a line short before it", strings.Replace(console(t0, end, e1, "INFO x", e2), "g3-nodelog 2 ", "x", 1), "line 2 of the copied log came as line 3"},
		{"after a cut event", console(t0, end, e1, events.Prefix+"{", e2), "line 2 of the copied log: not one whole event"},
		{"after other text", console(t0, end, e1, "WARN hea"+e2), "line 2 of the copied log: not one whole event"},
		{"before other text", console(t0, end, e1, e2+"WARN x"), "line 2 of the copied log: not one whole event"},
		{"after a cut event in its line", console(t0, end, e1, events.Prefix+"{"+e2), "line 2 of the copied log: not one whole event"},
		{"after a line with only the start of an event", console(t0, end, e1, events.Prefix, e2), "line 2 of the copied log: not one whole event"},
		{"after the start of an event", console(t0, end, e1, events.Prefix+e2), "line 2 of the copied log: not one whole event"},
		{"after an event in its line", console(t0, end, e1+e2), "line 1 of the copied log: not one whole event"},
		{"in a last line without its end", console(t0, t0, e1) + strings.TrimSpace(consoleLine(4, "log u1 0 "+e2)), ""},
		{"before a line of another length", strings.Replace(console(t0, end, e1, e2, e3), "g3-nodelog 3 ", "g3-nodelog 3 1", 1), "line 3 of the copied log came as line 3"},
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

// An event was logged after the pass that comes before it in the copy,
// also when it is dated before that.
func TestNodeLogOrder(t *testing.T) {
	end := t0.Add(time.Minute)
	file := filepath.Join(t.TempDir(), "console")
	text := console(t0, t0, eventLine("a", 1, t0.Add(-time.Hour), "cas", "{}"))
	for i, s := range []string{fmt.Sprintf("read %d", end.Unix()), "log u1 0 " + eventLine("a", 2, t0, "cas", "{}"), "log u1 0 " + eventLine("a", 3, end.Add(time.Second), "cas", "{}")} {
		text += consoleLine(4+i, s)
	}
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := readNodeLog(file)
	var got []time.Duration
	for _, e := range l.Events {
		got = append(got, time.Unix(0, e.Realtime).Sub(t0))
	}
	if want := []time.Duration{-time.Hour, time.Minute, time.Minute + time.Second}; err != nil || !slices.Equal(got, want) {
		t.Errorf("readNodeLog() has events at %v after t0, %v; want %v", got, err, want)
	}
}
