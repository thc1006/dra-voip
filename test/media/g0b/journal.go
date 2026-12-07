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
	"fmt"
	"path/filepath"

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

// clockScript prints CLOCK_MONOTONIC and CLOCK_REALTIME in ns.
const clockScript = `import time; print(time.clock_gettime_ns(time.CLOCK_MONOTONIC), time.time_ns())`

// journalWatch reads one machine's journal from a saved cursor when the
// run ends, never by wall clock, which may have jumped: the boots it saw,
// the kernel's clock messages and chronyd's.
type journalWatch struct {
	d       Deps
	dir     string
	machine string
	at      JournalStart
	recs    []MonitorRecord
}

func newJournalWatch(d Deps, rc RunContext, machine string) *journalWatch {
	w := &journalWatch{d: d, dir: rc.Dir, machine: machine}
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
