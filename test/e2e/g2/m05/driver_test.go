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

package m05

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/sipua"
)

// driver runs script after sourcing m05.sh with the output directory
// out, and fails the test if it fails.
func driver(t *testing.T, out, script string) {
	t.Helper()
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", `source "$1/test/e2e/g2/m05.sh" "$2"`+"\n"+script, "m05", repo, out)
	cmd.Env = append(os.Environ(), "GATEFAULT_VARIANT=planned")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("driver: %v\n%s", err, b)
	}
}

// The trigger log mark writes is the one steps reads.
func TestDriverMark(t *testing.T) {
	out, start := t.TempDir(), time.Now()
	driver(t, out, `for i in {1..7}; do mark trigger $i; mark action $i; done`)
	log, err := gatefault.ReadHold(filepath.Join(out, "trigger.log"))
	if err != nil {
		t.Fatal(err)
	}
	if s := steps(log); len(s) != scheduleSteps || s[0].trigger.Before(start) || s[0].trigger.After(time.Now()) {
		t.Errorf("steps = %v, want %d from now", s, scheduleSteps)
	}
}

// place gives sipcase the call's scripts and UAs, and each try of a call
// its own Call-ID.
func TestDriverPlace(t *testing.T) {
	out := t.TempDir()
	driver(t, out, `name=net subnet=10.89.0.0/24 cp_ip=10.89.0.2
mkdir "$out/bin"
printf '#!/bin/sh\nfor a; do [ "$p" != -out ] || d=$a; p=$a; done\nprintf "%%s\\n" "$@" >"$d/args"\n' >"$out/bin/sipcase"
chmod +x "$out/bin/sipcase"
place c2 1 ua-c ua-d
place c3 1 ua-e ua-f
place c3 2 ua-e ua-f
wait`)
	for _, tc := range []struct {
		dir, want string
	}{
		{"c2-1", "-a\n" + out + "/c2-1/scripts/ua-a.json\n-b\n" + out + "/c2-1/scripts/ua-b.json\n-a-ua\nua-c\n-b-ua\nua-d\n"},
		{"c3-1", "-a\n" + out + "/c3-1/scripts/ua-a.json\n-b\n\n-a-ua\nua-e\n-b-ua\nua-f\n"},
	} {
		b, err := os.ReadFile(filepath.Join(out, tc.dir, "args"))
		if err != nil || !strings.Contains(string(b), tc.want) {
			t.Errorf("sipcase args of %s = %q, %v; want them to contain %q", tc.dir, b, err, tc.want)
		}
	}
	ids := map[string]bool{}
	for _, tc := range []struct{ script, prefix string }{
		{"c2-1/scripts/ua-a.json", "m05c2-1-"}, {"c3-1/scripts/ua-a.json", "m05c3-1-"}, {"c3-2/scripts/ua-a.json", "m05c3-2-"}, {"c2-1/scripts/ua-b.json", ""},
	} {
		f, err := os.Open(filepath.Join(out, tc.script))
		if err != nil {
			t.Fatal(err)
		}
		s, err := sipua.ReadScript(f)
		_ = f.Close()
		if err != nil {
			t.Fatalf("%s: %v", tc.script, err)
		}
		if id := s[0].CallID; !strings.HasPrefix(id, tc.prefix) || (tc.prefix == "") != (id == "") {
			t.Errorf("%s: Call-ID %q, want one that starts %q", tc.script, id, tc.prefix)
		}
		ids[s[0].CallID] = true
	}
	if len(ids) != 4 {
		t.Errorf("Call-IDs %v, want three different ones and none", ids)
	}
}

// fire may follow place at once: sipcase fails if the triggers directory
// is there before it.
func TestDriverFire(t *testing.T) {
	out := t.TempDir()
	driver(t, out, `name=net subnet=10.89.0.0/24 cp_ip=10.89.0.2
mkdir "$out/bin"
printf '#!/bin/sh\nfor a; do [ "$p" != -out ] || d=$a; p=$a; done\nsleep 0.3\nmkdir "$d/triggers"\n' >"$out/bin/sipcase"
chmod +x "$out/bin/sipcase"
place n1 1 ua-e ua-f
fire n1-1 n1-invite
wait "$!"
[[ -e $out/n1-1/triggers/m05-n1-invite ]]`)
}

// calls_up places the calls and fires their steps in order, adds relay-2
// before the BYE of c5, and logs the first four steps.
func TestDriverSchedule(t *testing.T) {
	out := t.TempDir()
	driver(t, out, `log() { echo "$*" >>"$out/calls"; }
place() { log place "$@"; }
fire() { log fire "$@"; }
await() { :; }
r2_add() { log r2_add; }
calls_up`)
	b, err := os.ReadFile(filepath.Join(out, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	want := `place c1 1 ua-a ua-b
place c2 1 ua-c ua-d
place c5 1 ua-e ua-f
place c3 1 ua-g ua-h
fire c2-1 c2-invite
fire c5-1 c5-invite
r2_add
fire c5-1 c5-bye
`
	if string(b) != want {
		t.Errorf("driver calls:\n%s\nwant:\n%s", b, want)
	}
	log, err := gatefault.ReadHold(filepath.Join(out, "trigger.log"))
	if err != nil {
		t.Fatal(err)
	}
	if s := steps(log); len(s) != 4 {
		t.Errorf("steps = %v, want four", s)
	}
}
