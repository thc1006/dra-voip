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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// NodeLog is what nodelog.pl copied to a machine's serial console: every
// dra-voip-node event that machine logged up to the pass at To. The first
// pass was at From, by the machine's clock. An event dated before the pass
// that comes before it in the copy has that pass's time.
type NodeLog struct {
	From, To time.Time
	Events   []events.Event
	Voids    []string       // how the copy is not whole
	Replaced []events.Event // of the copies before it on the console
}

// maxPassInterval is the most time between two passes, normally 0.2 s. The
// copy does not have a log that was made and removed between two passes.
const maxPassInterval = 2 * time.Second

var nodeLogLine = regexp.MustCompile(`(?s)^g3-nodelog (\d+) (\d+) (log (\S+) (\d+) (.*)|read (\d+))$`)

// readNodeLog reads the copy in file, a serial console's log. Other
// writers have lines there too. A copy that starts again replaces the one
// before it, whose events go to Replaced. A last line without its end is
// read when its length is right. Without the file it is a copy of nothing.
func readNodeLog(file string) (NodeLog, error) {
	l, err := readNodeLogs(file)
	if err != nil {
		return l, err
	}
	if _, v := g1.Whole(l.Events); v != "" {
		l.Voids = append(l.Voids, v)
	}
	return l, nil
}

// readNodeLogs is readNodeLog for a machine on which processes of two Pods
// may run at once: it does not ask that one stopped before the next.
func readNodeLogs(file string) (NodeLog, error) {
	b, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return NodeLog{}, err
	}
	var l NodeLog
	next := 1
	restarts := map[string][]int{} // of the logs in the copy, by Pod UID
	for line := range strings.Lines(string(b)) {
		m := nodeLogLine.FindStringSubmatch(strings.TrimRight(line, "\r\n"))
		if m == nil {
			continue
		}
		whole := strconv.Itoa(len(m[3])) == m[2]
		if !whole && !strings.HasSuffix(line, "\n") {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		if n == 1 {
			l, next = NodeLog{Replaced: append(l.Replaced, l.Events...)}, 1
			clear(restarts)
		}
		if n != next || !whole {
			l.Voids = append(l.Voids, fmt.Sprintf("line %d of the copied log came as line %d with %d of %s bytes", next, n, len(m[3]), m[2]))
		}
		next = n + 1
		switch {
		case !whole:
		case strings.HasPrefix(m[3], "log "):
			r, _ := strconv.Atoi(m[5])
			restarts[m[4]] = append(restarts[m[4]], r)
			es, voids := readLines(m[6])
			for i := range es {
				if !l.To.IsZero() {
					es[i].Realtime = max(es[i].Realtime, l.To.UnixNano())
				}
			}
			l.Events = append(l.Events, es...)
			for _, v := range voids {
				l.Voids = append(l.Voids, fmt.Sprintf("line %d of the copied log: %s", n, v))
			}
		default:
			s, _ := strconv.ParseInt(m[7], 10, 64)
			at := time.Unix(s, 0)
			if l.From.IsZero() {
				l.From = at
			} else if d := at.Sub(l.To); d < 0 || d > maxPassInterval {
				l.Voids = append(l.Voids, fmt.Sprintf("the pass at %s came %s after the one before it", utc(at), d))
			}
			l.To = at
		}
	}
	for _, pod := range slices.Sorted(maps.Keys(restarts)) {
		rs := slices.Compact(slices.Sorted(slices.Values(restarts[pod])))
		for i := 1; i < len(rs); i++ {
			if rs[i] != rs[i-1]+1 {
				l.Voids = append(l.Voids, fmt.Sprintf("the copy has %d.log and %d.log of Pod %s and none between", rs[i-1], rs[i], pod))
			}
		}
	}
	return l, nil
}

// readLines returns the events in log, also those with other text in their
// line, and names each line that has the start of an event and is not one
// whole event.
func readLines(log string) (es []events.Event, voids []string) {
	for line := range strings.Lines(log) {
		line = strings.Trim(line, "\x00\r\n")
		starts, read, other, left := 0, 0, "", line
		for {
			before, rest, ok := strings.Cut(left, events.Prefix)
			other += before
			if !ok {
				break
			}
			starts++
			var e events.Event
			dec := json.NewDecoder(strings.NewReader(rest))
			if err := dec.Decode(&e); err != nil {
				left = rest
				continue
			}
			read++
			es = append(es, e)
			left = rest[dec.InputOffset():]
		}
		if starts > 0 && (starts > 1 || read == 0 || other != "") {
			voids = append(voids, fmt.Sprintf("not one whole event: %q", line))
		}
	}
	return es, voids
}

// covers returns what keeps l from holding every event from start to end,
// of which the last 2 s may come after its last pass. dra-voip-node must
// have run by end, and written an event in the 2 min before it unless it
// stopped: its events were at most 65 s apart in three lab runs.
func (l NodeLog) covers(start, end time.Time) []string {
	voids := slices.Clone(l.Voids)
	if l.From.IsZero() || l.From.After(start) {
		voids = append(voids, fmt.Sprintf("the copy starts at %s, after %s", utc(l.From), utc(start)))
	}
	if l.To.Before(end.Add(-2 * time.Second)) {
		voids = append(voids, fmt.Sprintf("the copy ends at %s, over 2 s before %s", utc(l.To), utc(end)))
	}
	by := slices.DeleteFunc(slices.Clone(l.Events), func(e events.Event) bool { return e.Realtime > end.UnixNano() })
	if len(by) == 0 {
		return append(voids, "the copy has no event by "+utc(end))
	}
	if e := by[len(by)-1]; e.Kind != "stop" && e.Realtime < end.Add(-2*time.Minute).UnixNano() {
		voids = append(voids, fmt.Sprintf("the copy's last event by %s is %s at %s", utc(end), e.Kind, utc(time.Unix(0, e.Realtime))))
	}
	return voids
}

// rest returns the events from start to end that l does not have, of the
// copies it replaced and of logs, read in another way. It names each of
// them, and each line of logs that is not one whole event, and says when
// logs have no event.
func (l NodeLog) rest(logs []string, start, end time.Time) (rest []events.Event, voids []string) {
	type id struct {
		process string
		seq     uint64
	}
	in := map[id]bool{}
	for _, e := range l.Events {
		in[id{e.Process, e.Seq}] = true
	}
	read, voids := readLines(strings.Join(logs, "\n"))
	if len(read) == 0 {
		voids = append(voids, "the logs read over ssh have no event")
	}
	for _, e := range slices.Concat(l.Replaced, read) {
		if at := time.Unix(0, e.Realtime); !in[id{e.Process, e.Seq}] && within(at, start, end) {
			in[id{e.Process, e.Seq}] = true
			rest = append(rest, e)
			voids = append(voids, fmt.Sprintf("the copy does not have event %d of process %s, %s at %s", e.Seq, e.Process, e.Kind, utc(at)))
		}
	}
	return rest, voids
}

func utc(t time.Time) string { return t.UTC().Format(time.RFC3339) }
