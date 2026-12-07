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

func TestJournalStart(t *testing.T) {
	for _, m := range []string{"lab-host", "ua-2"} {
		f := newLabFake(t)
		f.answer = journalFake("", "", "", "")
		d := testDeps(t, f)
		rc := monRun(t)
		w := newJournalWatch(d, rc, m)
		if err := w.start(context.Background()); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(rc.Dir, "lab/journal-start-"+m+".json"))
		if err != nil || !strings.Contains(string(b), cursor) || !strings.Contains(string(b), `"monotonicNS": 123456789`) || len(w.recs) != 3 || !w.recs[2].Ready {
			t.Errorf("%s: %s, %v, %+v", m, b, err, w.recs)
		}
		host := map[bool]string{true: "sudo -n -- journalctl", false: "sudo -n journalctl"}[m == "lab-host"]
		if c := f.called("journalctl"); len(c) != 1 || !strings.Contains(c[0], host) || strings.Contains(c[0], "_HOSTNAME") {
			t.Errorf("%s: calls %q", m, c)
		}
	}
	f := newLabFake(t)
	f.answer = func(where string, argv []string) (string, error, bool) {
		return `{"__CURSOR":""}` + "\n", nil, strings.Contains(strings.Join(argv, " "), "journalctl")
	}
	w := newJournalWatch(testDeps(t, f), monRun(t), "ua-1")
	if err := w.start(context.Background()); err == nil || w.recs[0].End != EndFailedToStart {
		t.Errorf("no cursor: %v, %+v", err, w.recs[0])
	}
}
