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

package sip

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/test/media/capture"
)

func TestNG15Lost(t *testing.T) {
	good, queries, _ := m19Run(t)
	id := queries[0].CallID
	_, offer := good.offers()
	early := good
	at := func(after time.Duration, from, to string) Run {
		r := early
		r.Bridge = slices.Clone(r.Bridge)
		for i, u := range r.Bridge {
			if bytes.Contains(u.Payload, []byte(rollbackCall)) {
				r.Bridge[i].At, r.Bridge[i].Payload = offer.Add(after), bytes.Replace(u.Payload, []byte(from), []byte(to), 1)
			}
		}
		slices.SortStableFunc(r.Bridge, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
		return r
	}
	drop(&good, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(rollbackCall)) })
	restored := good
	i := slices.IndexFunc(good.Bridge, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte("-2-c-ro")) })
	restore := good.Bridge[i]
	restore.At, restore.Payload = offer.Add(4*time.Second), append([]byte("x"), bytes.Replace(restore.Payload, []byte("-2-c-ro"), []byte("-2-c-xo"), 1)...)
	restored.Bridge = append(slices.Clone(good.Bridge), restore)
	restored.BridgeStats.Frames++
	restored.BridgeStderr = tcpdumpStderr(restored.BridgeStats.Frames, restored.BridgeStats.Frames, 0)
	slices.SortStableFunc(restored.Bridge, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
	cut := good
	cut.BridgeStderr = ""
	pod := func(restarts int32) (p corev1.Pod) {
		p.UID, p.Status.Conditions = "u1", []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "kamailio", RestartCount: restarts,
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(offer.Add(3 * time.Second))}}}}
		return p
	}
	// ua-b refuses 10 ms after the offer.
	restart, ended := Restart{Before: pod(0), After: pod(1), Deleted: offer.Add(5 * time.Millisecond)}, offer.Add(6*time.Millisecond)
	before, none := restart, restart
	before.Deleted, none.After = offer.Add(-time.Millisecond), pod(0)
	const up = "0(1) INFO: <script>: G2-READY\n"
	for _, tc := range []struct {
		name    string
		run     Run
		restart Restart
		ended   time.Time
		log     string
		want    string // ng15-undone, ng15-block and ng15-restart
	}{
		{"nothing done", good, restart, ended, up, "fail holds holds"},
		{"rolled back", at(4*time.Second, "", ""), restart, ended, up, "holds holds holds"},
		{"rolled back before the new container", early, restart, ended, up, "void holds void"},
		{"another re-INVITE rolled back", at(4*time.Second, "-2-c-rb", "-9-c-rb"), restart, ended, up, "fail holds holds"},
		{"restored", restored, restart, ended, up, "holds holds holds"},
		{"logged", good, restart, ended, up + unknownLine(7, id), "holds holds holds"},
		{"another call logged", good, restart, ended, up + unknownLine(7, "other"), "fail holds holds"},
		{"nothing in a cut capture", cut, restart, ended, up, "void holds holds"},
		{"stopped before the offer", good, before, ended, up, "void holds void"},
		{"ended after the refusal", good, restart, offer.Add(time.Second), up, "void holds void"},
		{"not restarted", good, none, ended, up, "void holds void"},
	} {
		if obs := NG15Lost(tc.run, tc.restart, tc.ended, tc.log); resultsOf(obs) != tc.want {
			t.Errorf("%s: %s, want %s: %+v", tc.name, resultsOf(obs), tc.want, obs)
		}
	}
	const sha = "d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae"
	dir := t.TempDir()
	if obs, _, err := ReadNG15Lost(dir, sha, "g0b"); err != nil || resultsOf(obs) != "void void void" {
		t.Errorf("an empty directory: %s, %v; want every row void", kinds(obs), err)
	}
	if err := os.WriteFile(filepath.Join(dir, kamailioLog), []byte(up+" 7(12) ERR"), 0o644); err != nil {
		t.Fatal(err)
	}
	if obs, _, err := ReadNG15Lost(dir, sha, "g0b"); err != nil || !strings.Contains(fmt.Sprint(obs[0].Reasons), "without a newline") {
		t.Errorf("a cut log of Kamailio: %+v, %v; want it named", obs, err)
	}
}
