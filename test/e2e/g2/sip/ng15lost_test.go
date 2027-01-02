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
	"crypto/md5"
	"fmt"
	"slices"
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
	drop(&good, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(rollbackCall)) })
	relay := good.Bridge[slices.IndexFunc(good.Bridge, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte("-2-c-ro")) })].Dst
	// ng is a request of Kamailio for the re-INVITE with CSeq cseq, 4 s after
	// its offer, and the relay's reply result, if any, 1 ms later.
	cookie := 1000
	ng := func(cmd, cseq, suffix, epoch, result string) []capture.UDP {
		cookie++
		call := id
		if suffix == "-rb" {
			call = rollbackCall + id
		}
		q := ngDatagram(cookie, kamNG, relay, "command", cmd, "call-id", call, "dra-relay-epoch", epoch,
			"dra-request-id", fmt.Sprintf("%x-%s-c%s", md5.Sum([]byte(id)), cseq, suffix))
		q.At = offer.Add(4 * time.Second)
		if result == "" {
			return []capture.UDP{q}
		}
		return []capture.UDP{q, {At: q.At.Add(time.Millisecond), Src: relay, Dst: kamNG, Payload: fmt.Appendf(nil, "c%d d6:result%d:%se", cookie, len(result), result)}}
	}
	with := func(udps ...[]capture.UDP) Run {
		r, more := good, slices.Concat(udps...)
		r.Bridge = append(slices.Clone(good.Bridge), more...)
		r.BridgeStats.Frames += len(more)
		r.BridgeStderr = tcpdumpStderr(r.BridgeStats.Frames, r.BridgeStats.Frames, 0)
		slices.SortStableFunc(r.Bridge, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
		return r
	}
	cut := func(r Run) Run { r.BridgeStderr = ""; return r }
	rollback := ng("query", "2", "-rb", "ep-1", "ok")
	refused, stale := ng("query", "2", "-rb", "ep-1", "error"), ng("query", "2", "-rb", "ep-9", "error")
	restoreOffer, restoreAnswer := ng("offer", "2", "-xo", "ep-1", "ok"), ng("answer", "2", "-xa", "ep-1", "ok")
	early := slices.Clone(rollback)
	early[0].At, early[1].At = offer.Add(20*time.Millisecond), offer.Add(21*time.Millisecond)
	// silent clears the second of ua-b's recording from second n on.
	silent := func(r Run, n int) Run {
		r.B.WAV = slices.Clone(r.B.WAV)
		clear(r.B.WAV[n*8000 : (n+1)*8000])
		return r
	}
	stopped := silent(with(rollback), 25)
	stopped.A.Stopped = offer.Add(10 * time.Second)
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
	for _, tc := range []struct {
		name    string
		run     Run
		restart Restart
		ended   time.Time
		want    string // ng15-undone, ng15-media, ng15-block and ng15-restart
	}{
		{"nothing done", good, restart, ended, "fail void holds holds"},
		{"rolled back", with(rollback), restart, ended, "holds holds holds holds"},
		{"silent before the rollback", silent(with(rollback), 12), restart, ended, "holds holds holds holds"},
		{"silent within a second of the rollback", silent(with(rollback), 14), restart, ended, "holds holds holds holds"},
		{"silent after the rollback", silent(with(rollback), 20), restart, ended, "holds fail holds holds"},
		{"silent once ua-a was stopped", stopped, restart, ended, "holds holds holds holds"},
		{"rolled back before the new container", with(early), restart, ended, "void holds holds void"},
		{"another re-INVITE rolled back", with(ng("query", "9", "-rb", "ep-1", "ok")), restart, ended, "fail void holds holds"},
		{"a rollback without a reply", with(rollback[:1]), restart, ended, "fail void holds holds"},
		{"a refused rollback", with(refused), restart, ended, "fail void holds holds"},
		{"a rollback with another epoch", with(stale), restart, ended, "fail void holds holds"},
		{"a rollback with another epoch and a restore", with(stale, restoreOffer, restoreAnswer), restart, ended, "fail holds holds holds"},
		{"a rollback with another epoch in a cut capture", cut(with(stale)), restart, ended, "fail void holds holds"},
		{"restored", with(refused, restoreOffer, restoreAnswer), restart, ended, "holds holds holds holds"},
		{"a restore without its answer", with(refused, restoreOffer), restart, ended, "fail void holds holds"},
		{"a restore whose offer is refused", with(ng("offer", "2", "-xo", "ep-1", "error"), restoreAnswer), restart, ended, "fail void holds holds"},
		{"nothing in a cut capture", cut(good), restart, ended, "void void holds holds"},
		{"stopped before the offer", good, before, ended, "void void holds void"},
		{"ended after the refusal", good, restart, offer.Add(time.Second), "void void holds void"},
		{"not restarted", good, none, ended, "void void holds void"},
	} {
		if obs := NG15Lost(tc.run, tc.restart, tc.ended); resultsOf(obs) != tc.want {
			t.Errorf("%s: %s, want %s: %+v", tc.name, resultsOf(obs), tc.want, obs)
		}
	}
	const sha = "d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae"
	if obs, _, err := ReadNG15Lost(t.TempDir(), sha, "g0b"); err != nil || resultsOf(obs) != "void void void void" {
		t.Errorf("an empty directory: %s, %v; want every row void", kinds(obs), err)
	}
}
