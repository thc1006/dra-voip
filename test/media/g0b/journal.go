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
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// JournalStart is lab/journal-start-<machine>.json: the cursor and boot
// of the journal's last entry, which may be old, when monitoring began,
// with the machine's monotonic and real time and the host's then.
type JournalStart struct {
	Cursor      string `json:"cursor"`
	BootID      string `json:"bootID"`
	MonotonicNS int64  `json:"monotonicNS"`
	RealtimeNS  int64  `json:"realtimeNS"`
	HostNS      int64  `json:"hostNS"`
}

// journalEnd is lab/journal-end-<machine>.json: the cursor, boot and real
// time of the last entry a run read of the journal, and the host's time
// then.
type journalEnd struct {
	Cursor     string `json:"cursor"`
	BootID     string `json:"bootID"`
	RealtimeNS int64  `json:"realtimeNS"`
	HostNS     int64  `json:"hostNS"`
}

// clockScript prints CLOCK_MONOTONIC and CLOCK_REALTIME in ns.
const clockScript = `import time; print(time.clock_gettime_ns(time.CLOCK_MONOTONIC), time.time_ns())`

// kernelClockWords mark the kernel messages evidence keeps.
var kernelClockWords = regexp.MustCompile(`pvclock|clocksource|tsc|kvm-clock`)

// ipv4 is an address a chronyd message may name its source by.
var ipv4 = regexp.MustCompile(`\b\d{1,3}(\.\d{1,3}){3}\b`)

// sourceName is how else chronyd names a source: an IPv6 address, a name
// in parentheses or the word after "source".
var sourceName = regexp.MustCompile(`[0-9A-Fa-f]{0,4}(:[0-9A-Fa-f]{0,4}){2,7}|\([^)]*\)|source \S+`)

// maskSources hides the sources a chronyd message names.
func maskSources(m string) string {
	return sourceName.ReplaceAllStringFunc(ipv4.ReplaceAllString(m, "<source>"), func(x string) string {
		if strings.HasPrefix(x, "source ") {
			return "source <source>"
		}
		return "<source>"
	})
}

// journalWatch reads one machine's journal from a saved cursor when the
// run ends, never by wall clock, which may have jumped: the boots it saw,
// the kernel's clock messages and chronyd's.
type journalWatch struct {
	d       Deps
	dir     string
	priv    string // the state directory's host/run-<runID>
	machine string
	at      JournalStart
	recs    []MonitorRecord
	bootIDs []string
	chronyd []string
}

func newJournalWatch(d Deps, rc RunContext, machine string) *journalWatch {
	w := &journalWatch{d: d, dir: rc.Dir, priv: hostRunDir(d, rc), machine: machine}
	for _, s := range []struct{ source, file string }{{"boot-id-change", "journal-boot"}, {"kernel-clock-message", "kernel"}, {"clock-step", "chronyd"}} {
		w.recs = append(w.recs, MonitorRecord{Source: s.source, Host: machine, File: "lab/" + s.file + "-" + machine + ".txt"})
	}
	return w
}

func (w *journalWatch) journalctl(ctx context.Context, args ...string) ([]byte, error) {
	argv := append([]string{"journalctl"}, args...)
	if w.machine == lab.HostRole {
		return w.d.sudo(ctx, argv...)
	}
	return w.d.vm(ctx, w.machine, append([]string{"sudo", "-n"}, argv...)...)
}

func (w *journalWatch) start(ctx context.Context) error {
	out, err := w.journalctl(ctx, "-n", "1", "-o", "json", "--output-fields=_BOOT_ID")
	var e struct{ Cursor, BootID string }
	if err == nil {
		var raw map[string]string
		if err = json.Unmarshal(bytes.TrimSpace(out), &raw); err == nil {
			e.Cursor, e.BootID = raw["__CURSOR"], raw["_BOOT_ID"]
		}
	}
	var clocks []byte
	if err == nil {
		w.at.HostNS = w.d.Now().UnixNano()
		if w.machine == lab.HostRole {
			clocks, err = w.d.host(ctx, "python3", "-I", "-c", clockScript)
		} else {
			clocks, err = w.d.vm(ctx, w.machine, "python3", "-I", "-c", clockScript)
		}
	}
	if err == nil {
		w.at.Cursor, w.at.BootID = e.Cursor, e.BootID
		_, err = fmt.Sscan(string(clocks), &w.at.MonotonicNS, &w.at.RealtimeNS)
	}
	if err == nil && (e.Cursor == "" || e.BootID == "") {
		err = fmt.Errorf("no cursor or boot ID in %q", out)
	}
	if err == nil {
		err = lab.WriteRecord(filepath.Join(w.dir, "lab", "journal-start-"+w.machine+".json"), w.at)
	}
	now := w.d.Now()
	for i := range w.recs {
		w.recs[i].Ready, w.recs[i].From = err == nil, now
		if err != nil {
			w.recs[i].End = EndFailedToStart
		}
	}
	if err != nil {
		return fmt.Errorf("journal of %s: %w", w.machine, err)
	}
	return nil
}

// entries parses journalctl -o json output, one entry a line.
func entries(out []byte) ([]map[string]string, error) {
	var es []map[string]string
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var e map[string]string
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, fmt.Errorf("journal entry %d: %w", len(es)+1, err)
		}
		es = append(es, e)
	}
	return es, sc.Err()
}

func (w *journalWatch) stop(ctx context.Context) []MonitorRecord {
	if !w.recs[0].Ready {
		return w.recs
	}
	ids, err := w.journalctl(ctx, "--cursor", w.at.Cursor, "-o", "json", "--output-fields=_BOOT_ID")
	var boots []map[string]string
	if err == nil {
		boots, err = entries(ids)
	}
	// journalctl starts anywhere, exit 0, at a cursor no longer there.
	if err == nil && (len(boots) == 0 || boots[0]["__CURSOR"] != w.at.Cursor) {
		err = fmt.Errorf("the journal no longer starts at the saved cursor")
	}
	var lines [3][]string
	for _, b := range boots {
		if !slices.Contains(w.bootIDs, b["_BOOT_ID"]) {
			w.bootIDs = append(w.bootIDs, b["_BOOT_ID"])
		}
		lines[0] = append(lines[0], b["__REALTIME_TIMESTAMP"]+" "+b["__MONOTONIC_TIMESTAMP"]+" "+b["_BOOT_ID"])
	}
	var full []byte
	for i, args := range [][]string{{"_TRANSPORT=kernel", "--after-cursor"}, {"-u", "chrony", "--after-cursor"}} {
		var out []byte
		if err == nil {
			out, err = w.journalctl(ctx, append(args, w.at.Cursor, "-o", "json", "--output-fields=MESSAGE")...)
		}
		var es []map[string]string
		if err == nil {
			es, err = entries(out)
		}
		for _, e := range es {
			m := e["__REALTIME_TIMESTAMP"] + " " + e["__MONOTONIC_TIMESTAMP"] + " " + e["_BOOT_ID"] + " " + e["MESSAGE"]
			if i == 1 {
				w.chronyd = append(w.chronyd, e["MESSAGE"])
				lines[2] = append(lines[2], maskSources(m))
			} else if kernelClockWords.MatchString(e["MESSAGE"]) {
				lines[1] = append(lines[1], m)
			}
		}
		if i == 0 {
			full = out
		}
	}
	end, to := EndStopped, w.d.Now()
	if err != nil {
		end = EndLost
	} else {
		last := boots[len(boots)-1]
		us, _ := strconv.ParseInt(last["__REALTIME_TIMESTAMP"], 10, 64)
		err = lab.WriteRecord(filepath.Join(w.dir, "lab", "journal-end-"+w.machine+".json"),
			journalEnd{Cursor: last["__CURSOR"], BootID: last["_BOOT_ID"], RealtimeNS: us * 1000, HostNS: to.UnixNano()})
	}
	for i := range w.recs {
		w.recs[i].End, w.recs[i].To, w.recs[i].Samples = end, to, len(lines[i])
		if err == nil {
			err = os.WriteFile(filepath.Join(w.dir, w.recs[i].File), []byte(strings.Join(lines[i], "\n")+"\n"), 0o600)
		}
	}
	if err == nil {
		// The whole kernel log stays in the state directory; evidence has
		// its line count and hash.
		err = os.WriteFile(filepath.Join(w.dir, "lab", "kernel-"+w.machine+".sum"),
			[]byte(strconv.Itoa(bytes.Count(full, []byte("\n")))+" "+sha(full)+"\n"), 0o600)
	}
	if err == nil {
		err = os.MkdirAll(w.priv, 0o700)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(w.priv, "kernel-"+w.machine+".json"), full, 0o600)
	}
	if err != nil {
		for i := range w.recs {
			w.recs[i].End = EndLost
		}
	}
	return w.recs
}

// bootChanged reports a boot during the run.
func (w *journalWatch) bootChanged() bool { return len(w.bootIDs) > 1 }
