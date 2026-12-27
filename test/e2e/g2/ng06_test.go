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

package g2

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// newClaimRun returns NG06's part of a second start that holds:
// scratch-2's Claim c2 got OK with epoch e2, and c1 and c2 hold one
// RelayEpoch each.
func newClaimRun() NewClaim {
	r := numbered("block-state", `{"block":"b2","from":"Available","to":"Starting"}`, "authorize-result", `{"claim":"c2","result":"OK","epoch":"e2"}`)
	return NewClaim{Old: secondStart().Claim, New: resourceapi.ResourceClaim{ObjectMeta: metav1.ObjectMeta{UID: "c2"}},
		Pod:    corev1.Pod{Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}},
		Record: r, Mark: r[0],
		Epochs: []v1alpha1.RelayEpoch{{Spec: v1alpha1.RelayEpochSpec{ClaimUID: "c1", Epoch: "e1"}}, {Spec: v1alpha1.RelayEpochSpec{ClaimUID: "c2", Epoch: "e2"}}}}
}

// unready makes n's scratch-2 one that is not Ready and has no RelayEpoch,
// and that AuthorizeStart answered with result, if any.
func unready(n *NewClaim, result string) {
	n.Pod.Status.Conditions, n.Epochs = nil, n.Epochs[:1]
	n.Record[1].Data = json.RawMessage(`{"claim":"c2","result":"` + result + `","epoch":"e2"}`)
	if result == "" {
		n.Record = n.Record[:1]
	}
}

func TestNewClaimEpoch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*NewClaim)
		want   runjson.JudgmentResult
	}{
		{"as it should", func(*NewClaim) {}, "holds"},
		{"scratch-2 not Ready", func(n *NewClaim) { n.Pod.Status.Conditions = nil }, "void"},
		{"record with a gap", func(n *NewClaim) { n.Record = n.Record[1:] }, "void"},
		{"the old Claim again", func(n *NewClaim) { n.New.UID = "c1" }, "fail"},
		{"no OK for the new Claim", func(n *NewClaim) { n.Record = n.Record[:1] }, "void"},
		{"neither OK nor RelayEpoch for the new Claim", func(n *NewClaim) { n.Record, n.Epochs = n.Record[:1], n.Epochs[:1] }, "fail"},
		{"old Claim got a second epoch", func(n *NewClaim) {
			n.Epochs = append(n.Epochs, v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{ClaimUID: "c1", Epoch: "e3"}})
		}, "fail"},
		{"new Claim without an epoch", func(n *NewClaim) { n.Epochs = n.Epochs[:1] }, "fail"},
		{"the same epoch", func(n *NewClaim) { n.Epochs[1].Spec.Epoch = "e1" }, "fail"},
		{"OK twice", func(n *NewClaim) {
			n.Record = append(n.Record, events.Event{Seq: 3, Kind: "authorize-result", Data: json.RawMessage(`{"claim":"c2","result":"OK","epoch":"e2"}`)})
		}, "fail"},
		{"OK twice in a record with a gap", func(n *NewClaim) {
			again := n.Record[1]
			again.Seq++
			n.Record = append(n.Record[1:], again)
		}, "fail"},
		{"OK for another Claim too", func(n *NewClaim) {
			n.Record = append(n.Record, events.Event{Seq: 3, Kind: "authorize-result", Data: json.RawMessage(`{"claim":"c9","result":"OK","epoch":"e9"}`)})
		}, "holds"},
		{"not Ready, no answer", func(n *NewClaim) { unready(n, "") }, "void"},
		{"not Ready, only Unavailable", func(n *NewClaim) { unready(n, "Unavailable") }, "void"},
		{"not Ready, only CallerRejected", func(n *NewClaim) { unready(n, "CallerRejected") }, "void"},
		{"not Ready, refused", func(n *NewClaim) { unready(n, "SocketConflict") }, "fail"},
		{"not Ready, refused, record with a gap", func(n *NewClaim) { unready(n, "SocketConflict"); n.Record[1].Seq = 9 }, "fail"},
		{"not Ready, OK without a RelayEpoch", func(n *NewClaim) { unready(n, "OK") }, "fail"},
		{"Ready, only Unavailable", func(n *NewClaim) { n.Record[1].Data = json.RawMessage(`{"claim":"c2","result":"Unavailable"}`) }, "void"},
		{"refused, not OK", func(n *NewClaim) { n.Record[1].Data = json.RawMessage(`{"claim":"c2","result":"AlreadyAuthorized"}`) }, "fail"},
		{"OK with e1", func(n *NewClaim) { n.Record[1].Data = json.RawMessage(`{"claim":"c2","result":"OK","epoch":"e1"}`) }, "fail"},
		{"OK with e1 after a gap", func(n *NewClaim) {
			n.Record[1].Seq, n.Record[1].Data = 9, json.RawMessage(`{"claim":"c2","result":"OK","epoch":"e1"}`)
		}, "fail"},
	} {
		n := newClaimRun()
		tc.change(&n)
		if o := NewClaimEpoch(n); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

func TestNG06(t *testing.T) {
	u, s, n := setup(), secondStart(), newClaimRun()
	s.Epochs = n.Epochs
	files := secondStartFiles(t, u, s)
	files["scratch-2.json"], files["claim-scratch-2.json"], files["mark-scratch-2.json"] = n.Pod, n.New, n.Mark
	files["node-scratch-2-end.log"] = logFile(t, n.Record)
	obs, err := NG06(writeFiles(t, files))
	if err != nil {
		t.Fatalf("NG06() = %v", err)
	}
	var got []string
	for _, o := range obs {
		got = append(got, o.Kind+" "+string(o.Result))
	}
	if want := []string{"ng06-steps holds", "ng06-second-start holds", "ng06-policies holds", "ng06-new-claim-epoch holds"}; !slices.Equal(got, want) {
		t.Errorf("NG06() = %v, want %v", got, want)
	}
}

// A second start watched for less than 65 s voids the run, unless the new
// Claim was refused, or has a wrong epoch or none, which fails it.
func TestNG06ShortWindow(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*NewClaim)
		want   runjson.VerdictValue
	}{
		{"as it should", func(*NewClaim) {}, "INVALID"},
		{"scratch-2 not Ready", func(n *NewClaim) { n.Pod.Status.Conditions = nil }, "INVALID"},
		{"both Claims with one epoch", func(n *NewClaim) { n.Epochs[1].Spec.Epoch = "e1" }, "FAIL"},
		{"no OK for the new Claim", func(n *NewClaim) { n.Record = n.Record[:1] }, "INVALID"},
		{"new Claim refused", func(n *NewClaim) { n.Record[1].Data = json.RawMessage(`{"claim":"c2","result":"SocketConflict"}`) }, "FAIL"},
		{"new Claim without an epoch", func(n *NewClaim) { n.Epochs = n.Epochs[:1] }, "FAIL"},
	} {
		u, s, n := setup(), secondStart(), newClaimRun()
		u.Window = 10 * time.Second
		tc.change(&n)
		s.Epochs = n.Epochs
		files := secondStartFiles(t, u, s)
		files["scratch-2.json"], files["claim-scratch-2.json"], files["mark-scratch-2.json"] = n.Pod, n.New, n.Mark
		files["node-scratch-2-end.log"] = logFile(t, n.Record)
		obs, err := NG06(writeFiles(t, files))
		if err != nil {
			t.Fatalf("%s: NG06() = %v", tc.name, err)
		}
		r := g1.VariantRun{Observations: obs}
		if r.Judge(); r.Verdict.Value != tc.want || obs[0].Kind != "ng06-steps" || obs[0].Result != "void" {
			t.Errorf("%s: verdict %s %+v, want %s and ng06-steps void", tc.name, r.Verdict.Value, obs, tc.want)
		}
	}
}

// A file that is missing or cut voids NG06, unless another file shows what
// fails it.
func TestNG06Files(t *testing.T) {
	const pod, claim, mark, record = "scratch-2.json", "claim-scratch-2.json", "mark-scratch-2.json", "node-scratch-2-end.log"
	twice := func(n *NewClaim) { n.Record = append(n.Record, n.Record[1]) }
	epoch := func(n *NewClaim) {
		n.Epochs = append(n.Epochs, v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{ClaimUID: "c2", Epoch: "e3"}})
	}
	for _, tc := range []struct {
		name   string
		change func(*NewClaim)
		reads  []string // the files that show it
	}{
		{"as it should", func(*NewClaim) {}, nil},
		{"both Claims with one epoch", func(n *NewClaim) { n.Epochs[1].Spec.Epoch = "e1" }, []string{claim, "claim-scratch-1.json", epochsFile}},
		{"new Claim with two RelayEpochs", epoch, []string{claim, epochsFile}},
		{"new Claim without an epoch", func(n *NewClaim) { n.Epochs = n.Epochs[:1] }, []string{claim, epochsFile}},
		{"OK twice", twice, []string{claim, record}},
	} {
		for _, name := range []string{pod, claim, mark, record, "claim-scratch-1.json", epochsFile, "kill.json"} {
			for _, cut := range []bool{false, true} {
				s, n := secondStart(), newClaimRun()
				tc.change(&n)
				s.Epochs = n.Epochs
				files := secondStartFiles(t, setup(), s)
				files[pod], files[claim], files[mark], files[record] = n.Pod, n.New, n.Mark, logFile(t, n.Record)
				if delete(files, name); cut {
					files[name] = `{"metadata": {"uid": "c`
				}
				obs, err := NG06(writeFiles(t, files))
				if err != nil {
					t.Fatalf("%s, no %s: NG06() = %v", tc.name, name, err)
				}
				want := runjson.VerdictValue("FAIL")
				if tc.reads == nil || slices.Contains(tc.reads, name) {
					want = "INVALID"
				}
				r := g1.VariantRun{Observations: obs}
				if r.Judge(); r.Verdict.Value != want {
					t.Errorf("%s, no %s, cut %t: verdict %s %q, want %s", tc.name, name, cut, r.Verdict.Value, r.Verdict.Reasons, want)
				}
			}
		}
	}
}

// Without scratch-2's claim the run is void, but a second start that was
// authorized still fails it.
func TestNG06NoNewClaim(t *testing.T) {
	for answer, want := range map[string]string{"AlreadyAuthorized": "INVALID", "OK": "FAIL"} {
		s, n := secondStart(), newClaimRun()
		s.Record[3].Data = json.RawMessage(`{"claim":"c1","result":"` + answer + `"}`)
		files := secondStartFiles(t, setup(), s)
		files["scratch-2.json"], files["mark-scratch-2.json"], files["node-scratch-2-end.log"] = n.Pod, n.Mark, logFile(t, n.Record)
		obs, err := NG06(writeFiles(t, files))
		if err != nil {
			t.Fatalf("NG06() without claim-scratch-2.json = %v", err)
		}
		r := g1.VariantRun{Observations: obs}
		if r.Judge(); string(r.Verdict.Value) != want || obs[len(obs)-1].Result != "void" {
			t.Errorf("second start answered %s: verdict %s, %+v, want %s and ng06-new-claim-epoch void", answer, r.Verdict.Value, obs, want)
		}
	}
}
