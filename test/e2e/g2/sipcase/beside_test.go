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

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/media/capture"
)

// writeCall adds call name to the run in dir, with steps as ua-c's
// steps.jsonl.
func writeCall(t *testing.T, dir, name, steps string) {
	t.Helper()
	log, err := os.ReadFile(filepath.Join("..", "sip", "testdata", "m13", "ua-a", "sip.log"))
	if err != nil {
		t.Fatal(err)
	}
	for f, b := range map[string]string{"ua-c/out/steps.jsonl": steps, "ua-c/out/sip.log": string(log), "ua-c/out/exit-status": "0\n",
		"ua-d/out/sip.log": string(log), "ua-d/out/exit-status": "1\n"} {
		path := filepath.Join(dir, "calls", name, f)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReadBeside(t *testing.T) {
	dir := writeRun(t)
	writeCall(t, dir, "busy", `{"id": "call", "callID": "c1"}`+"\n"+`{"id": "end"}`+"\n")
	writeCall(t, dir, "early", `{"id": "call"}`+"\n")
	writeCall(t, dir, "ringing", "")
	if err := os.Remove(filepath.Join(dir, "calls", "early", "ua-d", "out", "sip.log")); err != nil {
		t.Fatal(err)
	}
	if err := noteStop(filepath.Join(dir, "calls", "busy"), "ua-d"); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"backend", "gate"} {
		from, to := filepath.Join("..", "gatefault", "testdata", "m10", f+".pcap"), filepath.Join(dir, "capture", f)
		b, err := os.ReadFile(from)
		_, st, readErr := capture.ReadUDP(from)
		if err := errors.Join(err, readErr, os.WriteFile(to+".pcap", b, 0o644), os.WriteFile(to+".pcap.stderr", []byte(fmt.Sprintf(
			"tcpdump: listening on lo\n%d packets captured\n%d packets received by filter\n0 packets dropped by kernel\n", st.Frames, 2*st.Frames)), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	r, err := sip.ReadBeside(dir, approved, "g0b")
	if err != nil || len(r.Calls) != 3 {
		t.Fatalf("ReadBeside() = %d calls (%v), want 3", len(r.Calls), err)
	}
	if len(r.Backend) == 0 || r.BackendErr != nil || len(r.Gate) == 0 || r.GateErr != nil || len(r.Bridge) == 0 {
		t.Errorf("ReadBeside() read %d backend directions (%v), %d gate datagrams (%v) and %d of the bridge, want some of each",
			len(r.Backend), r.BackendErr, len(r.Gate), r.GateErr, len(r.Bridge))
	}
	const probe = "clock/probe-worker-a.txt"
	if r.RelayClock < time.Hour || r.Unread[probe] == "" {
		t.Errorf("ReadBeside() without a probe of the relay's clock: %v, unread %q; want no bound", r.RelayClock, r.Unread)
	}
	var times []int64
	for _, d := range r.Backend {
		for _, m := range d.Messages {
			times = append(times, m.At.UnixNano()-1_000_000, m.At.UnixNano()+1_000_000)
		}
	}
	slices.Sort(times)
	probes := []byte("host boot-h 1 1\n")
	for _, at := range slices.Compact(times) {
		probes = fmt.Appendf(probes, "%d %d %d %d %d 0 0 boot-v 1 1\n", at, at-50_000, at, at, at+50_000)
	}
	if err := os.WriteFile(filepath.Join(dir, probe), probes, 0o644); err != nil {
		t.Fatal(err)
	}
	if r, err := sip.ReadBeside(dir, approved, "g0b"); err != nil || r.RelayClock <= 0 || r.RelayClock > 5*time.Millisecond || r.Unread[probe] != "" {
		t.Errorf("ReadBeside() with one: %v, unread %q (%v); want under 5 ms", r.RelayClock, r.Unread, err)
	}
	if r, err := sip.ReadBeside(dir, approved, "g0a-podman"); err != nil || r.RelayClock != 0 {
		t.Errorf("ReadBeside() on kind: %v (%v), want 0", r.RelayClock, err)
	}
	if busy := r.Calls[0]; busy.B.Stopped.IsZero() || !busy.A.Stopped.IsZero() {
		t.Errorf("ReadBeside() has stops %v and %v in busy, want only ua-d's", busy.A.Stopped, busy.B.Stopped)
	}
	for i, want := range []struct {
		name, id string
		unread   []string
	}{
		{"busy", "c1", nil},
		{"early", "", []string{"ua-c/out/steps.jsonl: no Call-ID in its first step", "ua-d/out/sip.log: missing or empty"}},
		{"ringing", "", []string{"ua-c/out/steps.jsonl: missing or empty"}},
	} {
		c := r.Calls[i]
		if c.Name != want.name || c.ID != want.id || !reflect.DeepEqual(c.Unread, want.unread) {
			t.Errorf("call %d is %s, ID %q, unread %q; want %+v", i, c.Name, c.ID, c.Unread, want)
		}
		if c.A.Name != "ua-c" || len(c.A.SIP) == 0 || c.A.Exit != "0" || c.B.Name != "ua-d" || c.B.Exit != "1" {
			t.Errorf("call %s has UAs %s (%d lines, exit %q) and %s (exit %q)", c.Name, c.A.Name, len(c.A.SIP), c.A.Exit, c.B.Name, c.B.Exit)
		}
	}

	// Captures cut inside a record, and then after their file headers. What
	// is before the cut is there to judge.
	for _, size := range []int64{1000, 24} {
		for _, f := range []string{"backend.pcap", "gate.pcap"} {
			if err := os.Truncate(filepath.Join(dir, "capture", f), size); err != nil {
				t.Fatal(err)
			}
		}
		r, err = sip.ReadBeside(dir, approved, "g0b")
		if err != nil || r.BackendErr == nil || r.GateErr == nil || (size > 24) != (len(r.Gate) > 0) {
			t.Errorf("ReadBeside() with captures of %d bytes: backend %v, gate %v, %d datagrams (%v); want an error for each", size, r.BackendErr, r.GateErr, len(r.Gate), err)
		}
	}
	if err := os.Remove(filepath.Join(dir, "capture", "gate.pcap")); err != nil {
		t.Fatal(err)
	}
	if r, _ = sip.ReadBeside(dir, approved, "g0b"); r.GateErr == nil || strings.Contains(r.GateErr.Error(), dir) {
		t.Errorf("ReadBeside() without gate.pcap: %v, want an error without %s", r.GateErr, dir)
	}
}

func TestJudgeBeside(t *testing.T) {
	for kase, want := range map[string]string{"m08": "m08-sip: void\n", "m14": "m14-placed: void\n"} {
		dir := writeRun(t)
		writeCall(t, dir, "retransmit", `{"id": "call", "callID": "c1"}`+"\n")
		var stdout strings.Builder
		if code := run(t.Context(), []string{"judge", "-oracle", approved, "-env", "g0b", kase, dir}, &stdout, io.Discard); code != 1 || !strings.Contains(stdout.String(), want) {
			t.Errorf("judge %s: exit %d, %q; want 1 and %q", kase, code, stdout.String(), want)
		}
	}
}
