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
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const cursor = "s=ab12;i=1f;b=b1;m=10;t=20;x=c3"

func entry(cur, boot, field, value string) string {
	return `{"__CURSOR":"` + cur + `","__REALTIME_TIMESTAMP":"1765108800000000","__MONOTONIC_TIMESTAMP":"5000000","_BOOT_ID":"` + boot + `","` + field + `":"` + value + `"}` + "\n"
}

// journalFake answers the four journalctl shapes on any machine.
func journalFake(first, boots, kernel, chrony string) func(string, []string) (string, error, bool) {
	return func(_ string, argv []string) (string, error, bool) {
		cmd := strings.Join(argv, " ")
		switch {
		case strings.HasPrefix(cmd, "python3 -I -c"):
			return "123456789 1765108800000000000\n", nil, true
		case strings.Contains(cmd, "journalctl -n 1 -o json --output-fields=_BOOT_ID"):
			return entry(cursor, "b1", "_BOOT_ID", "b1"), nil, true
		case strings.Contains(cmd, "journalctl --cursor "+cursor+" -o json --output-fields=_BOOT_ID"):
			return first + boots, nil, true
		case strings.Contains(cmd, "journalctl _TRANSPORT=kernel --after-cursor "+cursor):
			return kernel, nil, true
		case strings.Contains(cmd, "journalctl -u chrony --after-cursor "+cursor):
			return chrony, nil, true
		}
		return "", nil, false
	}
}

func TestJournalByCursor(t *testing.T) {
	first := entry(cursor, "b1", "_BOOT_ID", "b1")
	kernel := entry("k1", "b1", "MESSAGE", "clocksource: Switched to clocksource kvm-clock") + entry("k2", "b1", "MESSAGE", "eth0: link up")
	chrony := entry("c1", "b1", "MESSAGE", "System clock was stepped by 0.5 seconds") + entry("c2", "b1", "MESSAGE", "Selected source 203.0.113.9")
	for _, tc := range []struct {
		name, first, boots, end string
		changed                 bool
	}{
		{"a quiet run", first, "", EndStopped, false},
		{"a reboot", first, entry("x", "b2", "_BOOT_ID", "b2"), EndStopped, true},
		{"the cursor rotated away", entry("other", "b1", "_BOOT_ID", "b1"), "", EndLost, false},
	} {
		for _, m := range []string{"lab-host", "ua-2"} {
			f := newLabFake(t)
			f.answer = journalFake(tc.first, tc.boots, kernel, chrony)
			d := testDeps(t, f)
			rc := monRun(t)
			w := newJournalWatch(d, rc, m)
			if err := w.start(context.Background()); err != nil {
				t.Fatal(err)
			}
			recs := w.stop(context.Background())
			if len(recs) != 3 || recs[0].End != tc.end || w.bootChanged() != tc.changed {
				t.Fatalf("%s on %s: %+v, changed %v", tc.name, m, recs, w.bootChanged())
			}
			if tc.end != EndStopped {
				continue
			}
			for i, want := range []string{"", "Switched to clocksource kvm-clock", "stepped by 0.5"} {
				b, err := os.ReadFile(filepath.Join(rc.Dir, recs[i].File))
				if err != nil || !strings.Contains(string(b), want) || strings.Contains(string(b), "link up") || strings.Contains(string(b), "203.0.113.9") {
					t.Errorf("%s: %q, %v", recs[i].File, b, err)
				}
			}
			if len(w.chronyd) != 2 || recs[1].Samples != 1 {
				t.Errorf("chronyd %q, kernel samples %d", w.chronyd, recs[1].Samples)
			}
			host := "sudo -n -- journalctl"
			if m != "lab-host" {
				host = "sudo -n journalctl"
			}
			for _, c := range f.called("journalctl") {
				if !strings.Contains(c, host) || strings.Contains(c, "_HOSTNAME") {
					t.Errorf("call %q", c)
				}
			}
			if _, err := os.Stat(filepath.Join(rc.Dir, "lab/journal-start-"+m+".json")); err != nil {
				t.Error(err)
			}
			wantEnd := `"cursor": "` + cursor + `"`
			if tc.boots != "" {
				wantEnd = `"cursor": "x"`
			}
			if b, err := os.ReadFile(filepath.Join(rc.Dir, "lab/journal-end-"+m+".json")); err != nil || !strings.Contains(string(b), wantEnd) ||
				!strings.Contains(string(b), `"realtimeNS": 1765108800000000000`) {
				t.Errorf("journal end: %s, %v", b, err)
			}
			if b, err := os.ReadFile(filepath.Join(hostRunDir(d, rc), "kernel-"+m+".json")); err != nil || !strings.Contains(string(b), "link up") {
				t.Errorf("the whole kernel log: %q, %v", b, err)
			}
		}
	}
}

func TestMaskSources(t *testing.T) {
	for in, want := range map[string]string{
		"Selected source 203.0.113.9 (ntp.example.org)": "Selected source <source> <source>",
		"Source 2001:db8::1 replaced with 2001:db8::2":  "Source <source> replaced with <source>",
		"System clock was stepped by 0.5 seconds":       "System clock was stepped by 0.5 seconds",
	} {
		if got := maskSources(in); got != want {
			t.Errorf("maskSources(%q) = %q, want %q", in, got, want)
		}
	}
	if got := maskSource("D2F3989B,ntp.example.org,2"); got != "<unparsed>" {
		t.Errorf("a short tracking line: %q", got)
	}
}
