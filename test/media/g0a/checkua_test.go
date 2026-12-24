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

package g0a

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// uaOut writes a pjsua output directory as the wrapper leaves it after q.
func uaOut(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	writeUAOut(t, dir, files)
	return dir
}

func writeUAOut(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	base := map[string]string{
		"exit-status": "0\n",
		"stdout.log":  "You have 0 active call\n>>> ",
		"pjsua.log":   "12:00:01.000 pjsua_call.c  ....Call 0 state changed to CONFIRMED\n12:00:21.000 pjsua_core.c  PJSUA destroyed...\n",
	}
	for k, v := range files {
		base[k] = v
	}
	for k, v := range base {
		if err := os.WriteFile(filepath.Join(dir, k), []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := files["rec.wav"]; !ok {
		if err := wav.Write(filepath.Join(dir, "rec.wav"), 8000, tone.Sine(643, ToneAmplitude, 0, 8000, 8000)); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := files["wavpoll.txt"]; !ok {
		writePoll(t, dir)
	}
}

// writePoll writes a wavpoll.txt that ends at the size of dir's rec.wav.
func writePoll(t *testing.T, dir string) {
	t.Helper()
	info, err := os.Stat(filepath.Join(dir, "rec.wav"))
	if err != nil {
		t.Fatal(err)
	}
	// Two whole batches before the close, the recording anchors.
	poll := fmt.Sprintf("100 110 -1\n200 210 44\n300 310 3884\n400 410 7724\n500 510 %d\n", info.Size())
	if err := os.WriteFile(filepath.Join(dir, "wavpoll.txt"), []byte(poll), 0o644); err != nil {
		t.Fatal(err)
	}
}

// failed returns the checks that failed, by name.
func failed(checks []Check) map[string]error {
	out := map[string]error{}
	for _, c := range checks {
		if c.Err != nil {
			out[c.Name] = c.Err
		}
	}
	return out
}

func TestCheckUAGood(t *testing.T) {
	checks := CheckUA(uaOut(t, nil))
	if len(checks) != 6 {
		t.Errorf("%d checks, want 6: %+v", len(checks), checks)
	}
	if f := failed(checks); len(f) > 0 {
		t.Errorf("failed: %v", f)
	}
}

func TestCheckUAKilled(t *testing.T) {
	f := failed(CheckUA(uaOut(t, map[string]string{"exit-status": "137\n"})))
	if f["pjsua exit"] == nil {
		t.Error("exit status 137 passed")
	}
	for _, n := range []string{"call confirmed", "pjsua destroyed"} {
		if err := f[n]; err == nil || !strings.Contains(err.Error(), "pjsua did not quit on q") {
			t.Errorf("%s: %v, want it failed because pjsua did not quit on q", n, err)
		}
	}
}

func TestCheckUANoConfirmed(t *testing.T) {
	f := failed(CheckUA(uaOut(t, map[string]string{"pjsua.log": "PJSUA destroyed\n"})))
	if len(f) != 1 || f["call confirmed"] == nil {
		t.Errorf("failed %v, want only call confirmed", f)
	}
}

func TestCheckUAWAV(t *testing.T) {
	dir := uaOut(t, nil)
	rec := filepath.Join(dir, "rec.wav")
	b, err := os.ReadFile(rec)
	if err != nil {
		t.Fatal(err)
	}
	// What a killed pjsua leaves: samples, but a data length of 0.
	killed := append(append([]byte{}, b[:40]...), 0, 0, 0, 0)
	killed = append(killed, make([]byte, 3200)...)
	if err := os.WriteFile(rec, killed, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := failed(CheckUA(dir))["recording"]; !errors.Is(err, wav.ErrLengthMismatch) {
		t.Errorf("killed writer: %v, want ErrLengthMismatch", err)
	}

	if err := wav.Write(rec, 8000, nil); err != nil {
		t.Fatal(err)
	}
	if err := failed(CheckUA(dir))["recording"]; err == nil {
		t.Error("an empty recording passed")
	}
}

func TestCheckUAPoll(t *testing.T) {
	for _, tc := range []struct {
		name, poll, want string
	}{
		{"short", "100 110 -1\n200 210 44\n", "last read 44 bytes, rec.wav has 16044"},
		{"long", "100 110 -1\n200 210 16045\n", "last read 16045 bytes, rec.wav has 16044"},
		{"empty", "", "wavpoll.txt has no reads"},
		{"cut", "100 110 -1\n200 210 16044", "no newline"},
		{"shrinks", "100 110 16045\n200 210 16044\n", "size 16044 after 16045"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := failed(CheckUA(uaOut(t, map[string]string{"wavpoll.txt": tc.poll})))
			if err := f["last poll"]; len(f) != 1 || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("failed %v, want only last poll with %q", f, tc.want)
			}
		})
	}

	dir := uaOut(t, nil)
	if err := os.Remove(filepath.Join(dir, "wavpoll.txt")); err != nil {
		t.Fatal(err)
	}
	if f := failed(CheckUA(dir)); len(f) != 1 || !errors.Is(f["last poll"], os.ErrNotExist) {
		t.Errorf("no wavpoll.txt: failed %v, want only last poll with ErrNotExist", f)
	}
}

func TestCheckPolls(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "wavpoll.txt", "100 200 -1\n5100 5200 44\n10100 10200 3884\n")
	if c := CheckPolls(dir); c.Name != "wav polls" || c.Err != nil || c.Detail != "3 polls" {
		t.Errorf("CheckPolls = %+v", c)
	}
	// Cut short, as a killed wavpoll may leave it.
	writeFile(t, dir, "wavpoll.txt", "100 200 -1\n5100 52")
	if c := CheckPolls(dir); c.Err == nil || !strings.Contains(c.Err.Error(), "line 2") {
		t.Errorf("CheckPolls on a cut file = %+v", c)
	}
	writeFile(t, dir, "wavpoll.txt", "100 200 -1\n")
	writeFile(t, dir, "wavpoll-status", "1\n")
	if c := CheckPolls(dir); c.Err == nil || !strings.Contains(c.Err.Error(), "wavpoll exited with 1") {
		t.Errorf("CheckPolls with wavpoll-status = %+v", c)
	}
	if c := CheckPolls(t.TempDir()); c.Err == nil {
		t.Error("CheckPolls passed without wavpoll.txt")
	}
}

func TestCheckAnchors(t *testing.T) {
	for _, tc := range []struct {
		name, polls, log, err, detail string
	}{
		{"two anchors", "0 10 -1\n100 110 44\n200 210 3884\n300 310 7724\n400 410 8000\n", "", "",
			"2 anchors, widest gap at most 0.0 ms, excluded: none"},
		{"anchors and the close", "0 10 -1\n100 110 44\n240000000 240000010 3884\n480000000 480000010 7724\n500000000 500000010 11564\n", "", "",
			"2 anchors, widest gap at most 480.0 ms, excluded: 11564 bytes: last size change (close flush)"},
		{"no whole batch", "0 10 -1\n100 110 44\n200 210 1000\n300 310 2000\n", "", "no anchor", ""},
		{"two reads mid-batch", "0 10 44\n100 110 3884\n200 210 4000\n300 310 5000\n400 410 7724\n500 510 9000\n", "", "two mid-batch reads between anchors", ""},
		{"after the recorder disconnect", "0 10 -1\n100000000 100000010 44\n200000000 200000010 3884\n" +
			"300000000 300000010 7724\n400000000 400000010 11564\n500000000 500000010 11884\n",
			"00:00:00.250          conf_thread.c  .Port 5 (sip:ua-a@10.77.10.21) stop transmitting to port 2 (/run/pjsua/rec.wav)\n", "",
			"2 anchors, widest gap at most 200.0 ms, excluded: 11564 bytes: after recorder disconnect"},
		{"closed after 12 callbacks", "0 10 -1\n100 110 44\n200 210 44\n300 310 3884\n", "", "no anchor", ""},
	} {
		dir := t.TempDir()
		writeFile(t, dir, "wavpoll.txt", tc.polls)
		writeFile(t, dir, "pjsua.log", tc.log)
		c := checkAnchors(dir)
		if got := fmt.Sprint(c.Err); tc.err == "" && c.Err != nil || tc.err != "" && got != tc.err {
			t.Errorf("%s: error %v, want %q", tc.name, c.Err, tc.err)
		}
		if tc.detail != "" && c.Detail != tc.detail {
			t.Errorf("%s: detail %q, want %q", tc.name, c.Detail, tc.detail)
		}
	}
	if c := checkAnchors(t.TempDir()); c.Name != "recording anchors" || c.Err == nil {
		t.Errorf("checkAnchors without wavpoll.txt = %+v", c)
	}
}

// TestCheckAnchorsNoPolls checks that a UA with an empty wavpoll.txt
// leaves its pjsua.log closed.
func TestCheckAnchorsNoPolls(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "wavpoll.txt", "")
	writeFile(t, dir, "pjsua.log", "")
	checkAnchors(dir)
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skip("no /proc/self/fd:", err)
	}
	log := filepath.Join(dir, "pjsua.log")
	for _, fd := range fds {
		if p, _ := os.Readlink(filepath.Join("/proc/self/fd", fd.Name())); p == log {
			t.Errorf("fd %s is still open on %s", fd.Name(), log)
		}
	}
}
