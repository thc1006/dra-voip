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
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// q03Gap is g0run send-gaps' line of the packets of kind from the UA at
// 10.77.0.last, seen for 118 s, with a longest gap of ms.
func q03Gap(last int, kind string, ms int) string {
	return fmt.Sprintf(`{"src": "10.77.0.%d", "kind": %q, "from": "2026-12-25T00:00:10Z", "to": "2026-12-25T00:00:%02d.%03dZ", `+
		`"first": "2026-12-25T00:00:00Z", "last": "2026-12-25T00:01:58Z"}`, last, kind, 10+ms/1000, ms%1000)
}

// q03Gaps is a run whose UAs both had longest gaps of all ms, and in RTP
// of rtp ms.
func q03Gaps(all, rtp int) string {
	return `{"relay": "relay-1", "gaps": [` + strings.Join([]string{q03Gap(21, "all", all), q03Gap(21, "rtp", rtp), q03Gap(22, "all", all), q03Gap(22, "rtp", rtp)}, ", ") + `]}`
}

func TestQ03(t *testing.T) {
	for _, tc := range []struct {
		name, gaps string
		want       runjson.JudgmentResult
	}{
		{"under the window", q03Gaps(4000, 6000), "holds"},
		{"a gap of the window", q03Gaps(10000, 12000), "fail"},
		{"VAD off", q03Gaps(20, 20), "void"},
		{"a short call", strings.ReplaceAll(q03Gaps(4000, 6000), "00:01:58Z", "00:01:40Z"), "void"},
		{"ua-b not seen", strings.ReplaceAll(q03Gaps(4000, 6000), "10.77.0.22", "10.77.0.24"), "void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "gaps.json"): tc.gaps})
			obs, err := Q03(dir)
			if err != nil || len(obs) != 1 || obs[0].Kind != "q03-gap" || obs[0].Result != tc.want {
				t.Errorf("Q03() = %+v, %v; want q03-gap %s", obs, err, tc.want)
			}
		})
	}
}

// q03lab.sh runs the pair with VAD through relay-1 and measures its gaps.
func TestQ03Lab(t *testing.T) {
	env, calls := labfake.Lab(t, `case "$*" in
*"create -f -"*) cat >/dev/null ;;
*"pod relay-1 -o jsonpath"*) echo claim-1 ;;
*"resourceclaim -o json claim-1"*) echo '{"metadata": {"uid": "u1"}}' ;;
*"get setauthorities"*) echo '{"items": [{"spec": {"claimUID": "u1", "candidate": true}, "status": {"readBack": "Matched"}}]}' ;;
*) echo '{}' ;;
esac
`)
	labfake.WriteFiles(t, map[string]string{filepath.Join(strings.TrimPrefix(env[2], "STAGE="), "bin", "g0run"): "#!/bin/sh\necho \"g0run $*\" >>" + calls +
		"\n[ \"$1\" != send-gaps ] || echo '" + q03Gaps(4000, 6000) + "'\n"})
	out := t.TempDir()
	cmd := exec.Command(filepath.Join("..", "..", "..", "test", "e2e", "g3", "q03lab.sh"), out)
	cmd.Env = append(os.Environ(), env...)
	b, err := cmd.CombinedOutput()
	c, _ := os.ReadFile(calls)
	want := []string{"create -f -", "g0run lab-pair -g2 " + out, "-talk 2s -duration 120s -hold 130s", "g0run send-gaps -dir " + out + "/call -g2 " + out}
	if err != nil || !labfake.InOrder(string(c), want) {
		t.Errorf("q03lab.sh: %v\n%s\ncalls:\n%s\nwant %q in order", err, b, c, want)
	}
	if obs, err := Q03(out); err != nil || len(obs) != 1 || obs[0].Result != "holds" {
		t.Errorf("Q03() of q03lab.sh's run = %+v, %v; want it to hold", obs, err)
	}
}
