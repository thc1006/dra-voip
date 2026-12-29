//go:build g0a && linux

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

package kamailiocfg_test

import (
	"crypto/md5"
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

// The lab driver of M19's variant mixed chooses a call's Call-ID by the set
// that Kamailio will pick for it.
func TestG2PickOfDriver(t *testing.T) {
	m := newNGModel(t)
	k := startG2(t, m.sock(1)+m.sock(2)+m.sock(3))
	k.open(map[int]string{1: "1:1:claim-1:ep-1", 2: "1:1:claim-2:ep-2", 3: "1:1:claim-3:ep-3"})
	u := newUA(t, "callee", answerSDP)
	picked := map[string]bool{}
	for i := range 12 {
		// The hash takes four bytes at a time, so each length ends otherwise.
		id := fmt.Sprintf("m19-mixed-%s-%d", strings.Repeat("Z", i%4), i)
		out, err := exec.CommandContext(t.Context(), "bash", "-c", `source ../../e2e/g2/m19mixed.sh && echo $(($(pick "$1" 3) + 1))`, "-", id).Output()
		if err != nil {
			t.Fatal(err)
		}
		want := strings.TrimSpace(string(out))
		k.dial(id, offer, u)
		if got, _, _ := strings.Cut(k.dump("callset")[fmt.Sprintf("%x", md5.Sum([]byte(id)))], ":"); got != want {
			t.Errorf("call %s went to set %s, and pick says %s", id, got, want)
		}
		picked[want] = true
	}
	if len(picked) != 3 {
		t.Errorf("picked sets %v, want each of 1, 2 and 3", picked)
	}
}
