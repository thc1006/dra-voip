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
	"bytes"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// seeding is what seeded reads: manifests.yaml, the cluster's
// EndpointOwnerships and the formal run's seed.
type seeding struct {
	manifests string
	eos       []v1alpha1.EndpointOwnership
	seed      *runjson.Seed
}

// TestSeeded starts from the inventory a lab check run drew from its seed
// and the EndpointOwnerships the cluster held at its call.
func TestSeeded(t *testing.T) {
	manifests, err := os.ReadFile("testdata/m21/manifests.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(*seeding)
		want   string
	}{
		{"holds", func(*seeding) {}, ""},
		{"no seed", func(s *seeding) { s.seed = nil }, "the formal run has no seed"},
		{"another seed", func(s *seeding) { s.seed.Value++ }, "manifests.yaml is not what the formal run's seed 1797481863 draws"},
		{"the fixed inventory", func(s *seeding) { s.manifests = strings.TrimSuffix(s.manifests, "# seed 1797481862\n") },
			"is not what the formal run's seed 1797481862 draws"},
		{"a block not drawn in both", func(s *seeding) {
			s.manifests = strings.Replace(s.manifests, "port: 27746", "port: 27747", 1)
			s.eos[0].Spec.Blocks[0].RelayBackend.Port++
		}, "is not what the formal run's seed 1797481862 draws"},
		{"a byte added", func(s *seeding) { s.manifests += "\n" }, "is not what the formal run's seed"},
		{"another enrollment time", func(s *seeding) {
			s.manifests = strings.Replace(s.manifests, "04:32:46.037333844Z", "04:32:47Z", 1)
		}, ""},
		{"a second owner", func(s *seeding) {
			s.manifests = strings.Replace(s.manifests, "    reason: enroll\n", "    reason: enroll\n  - nodeName: worker-c\n", 1)
		}, "has 2 owners, want one"},
		{"a block not drawn", func(s *seeding) { s.eos[1].Spec.Blocks[0].RelayBackend.Port++ }, "EndpointOwnership demo.10.77.0.12 does not have the blocks"},
		{"an EndpointOwnership not drawn", func(s *seeding) {
			s.manifests = strings.Replace(s.manifests, "name: demo.10.77.0.12", "name: demo.10.77.0.13", 1)
		}, "the cluster has no EndpointOwnership demo.10.77.0.13"},
		{"a default drawn", func(s *seeding) {
			s.manifests = strings.Replace(s.manifests, "kamailioSetID: 382159", "kamailioSetID: 1", 1)
			s.eos[0].Spec.Blocks[0].KamailioSetID = 1
		}, "block ep-3c75aa47626393b9619de715 has set 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := seeding{string(manifests), lab5aAllocation(t).eos.Items, &runjson.Seed{Value: 1797481862}}
			tc.change(&s)
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "manifests.yaml"), []byte(s.manifests), 0o644); err != nil {
				t.Fatal(err)
			}
			err := seeded(dir, s.seed, s.eos)
			if got := fmt.Sprint(err); tc.want == "" && err != nil || tc.want != "" && !strings.Contains(got, tc.want) {
				t.Errorf("error %q, want %q", got, tc.want)
			}
		})
	}
	if err := seeded(t.TempDir(), &runjson.Seed{}, nil); err == nil {
		t.Error("no manifests.yaml: no error")
	}
}

// allocation is the cluster of a lab check run, which testdata/m21
// holds: relay-1 of set 390960 took the offer. Its RelayEpochs were taken
// after the drain, when relay-1's had ended; allocated reads only the
// spec fields that do not change over an epoch.
type allocation struct {
	relay  topology.Relay
	offer  map[string]string
	eos    v1alpha1.EndpointOwnershipList
	epochs v1alpha1.RelayEpochList
	sas    v1alpha1.SetAuthorityList
	claims resourceapi.ResourceClaimList
}

func lab5aAllocation(t *testing.T) allocation {
	t.Helper()
	a := allocation{
		relay: topology.Relay{Host: topology.Host{Name: "relay-1", IP: netip.MustParseAddr("10.77.0.11")}, SetID: 390960, NGPort: 16450},
		offer: map[string]string{"dra-claim-uid": "2b56ae6c-a273-4b82-a384-a0d5e5449128", "dra-relay-epoch": "bd84b48c13d892e0dfbd4010cffde4df"},
	}
	for name, v := range map[string]any{"endpointownerships.json": &a.eos, "relayepochs-at-call.json": &a.epochs,
		"setauthorities-at-call.json": &a.sas, "resourceclaims-at-call.json": &a.claims} {
		if err := ReadJSON("testdata/m21", name, v); err != nil {
			t.Fatal(err)
		}
	}
	return a
}

func TestAllocatedAndRegistered(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*allocation)
		want   string // in the error of allocated or else of registered
	}{
		{"holds", func(*allocation) {}, ""},
		{"no RelayEpoch of the claim", func(a *allocation) { a.offer["dra-claim-uid"] = "u2" }, `0 RelayEpochs have the offer's claim "u2"`},
		{"two RelayEpochs of the claim", func(a *allocation) { a.epochs.Items[0].Spec.ClaimUID = a.offer["dra-claim-uid"] }, "2 RelayEpochs"},
		{"another epoch", func(a *allocation) { a.offer["dra-relay-epoch"] = "e2" }, `the offer has epoch "e2"`},
		{"no block", func(a *allocation) { a.eos.Items = a.eos.Items[1:] }, "no EndpointOwnership has block"},
		{"no ResourceClaim", func(a *allocation) { a.claims.Items = a.claims.Items[:1] }, `not one ResourceClaim has UID "2b56ae6c`},
		{"two ResourceClaims of the UID", func(a *allocation) { a.claims.Items[0].UID = a.claims.Items[1].UID }, "not one ResourceClaim"},
		{"not allocated", func(a *allocation) { a.claims.Items[1].Status.Allocation = nil }, "was allocated [] of dra.voip"},
		{"another block allocated", func(a *allocation) { a.claims.Items[1].Status.Allocation.Devices.Results[0].Device = "ep-x" }, `allocated ["ep-x"]`},
		{"a device of another driver", func(a *allocation) { a.claims.Items[1].Status.Allocation.Devices.Results[0].Driver = "gpu.example.com" }, "allocated []"},
		{"a second block allocated", func(a *allocation) {
			r := &a.claims.Items[1].Status.Allocation.Devices.Results
			*r = append(*r, resourceapi.DeviceRequestAllocationResult{Driver: "dra.voip", Device: "ep-x"})
		}, `allocated ["ep-2dd21ac7c0c2b2878d6eb960" "ep-x"]`},
		{"the other relay's gate", func(a *allocation) { a.relay.IP = netip.MustParseAddr("10.77.0.12") }, "not to 10.77.0.11:16450, the gate of block"},
		{"another gate port", func(a *allocation) { a.relay.NGPort = 16424 }, "not to 10.77.0.11:16450"},
		{"another set", func(a *allocation) { a.relay.SetID = 382159 }, "the offer went to set 382159"},
		{"the epoch of another set", func(a *allocation) { a.epochs.Items[1].Spec.SetID = 382159 }, "RelayEpoch re-6b58d21a5e0975c2c0b0d080234dbbe5de58c2e7 has set 382159"},
		{"no SetAuthority", func(a *allocation) { a.sas.Items = a.sas.Items[2:] }, "no SetAuthority has set 390960"},
		{"another member", func(a *allocation) { a.sas.Items[1].Spec.Member = "udp:10.77.0.11:16424" }, `set-390960 has member "udp:10.77.0.11:16424"`},
		{"another claim", func(a *allocation) { a.sas.Items[1].Spec.ClaimUID = "u2" }, `set-390960 has claim "u2"`},
		{"another epoch registered", func(a *allocation) { a.sas.Items[1].Spec.Epoch = "e2" }, `epoch "e2"`},
		{"not a candidate", func(a *allocation) { a.sas.Items[1].Spec.Candidate = false }, "candidate false"},
		{"two sets of the claim", func(a *allocation) { a.sas.Items[0].Spec.ClaimUID = a.offer["dra-claim-uid"] }, "set-382159 of set 382159 has claim"},
		{"not read back", func(a *allocation) { a.sas.Items[1].Status.ReadBack = "Mismatched" }, `read back "Mismatched"`},
		{"an older term read back", func(a *allocation) { a.sas.Items[1].Status.Term = 1 }, "at term 1, revision 3"},
		{"an older revision read back", func(a *allocation) { a.sas.Items[1].Status.Revision = 2 }, "at term 2, revision 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := lab5aAllocation(t)
			tc.change(&a)
			re, b, err := allocated(a.relay, a.offer, a.eos.Items, a.epochs.Items, a.claims.Items)
			if err == nil {
				err = registered(re, b, a.sas.Items)
			}
			if got := fmt.Sprint(err); tc.want == "" && err != nil || tc.want != "" && !strings.Contains(got, tc.want) {
				t.Errorf("error %q, want %q", got, tc.want)
			}
		})
	}
}

// m21Run lays out, in a new directory, the path run whose allocation
// testdata/m21 holds, with the bridge capture of its call, and returns
// the directory and lab-formal.json as that call's judged M01 run, with
// the path judgments M21 repeats, path-drawn and an rtcp judgment.
func m21Run(t *testing.T) (string, runjson.Run) {
	t.Helper()
	dir := t.TempDir()
	_, tp := lab5a(t)
	topo, err := json.Marshal(tp)
	files := map[string]string{"call/capture/bridge.pcap": "../../media/g0b/testdata/g2-sip-ng.pcap"}
	for _, name := range []string{"endpointownerships.json", "relayepochs-at-call.json", "resourceclaims-at-call.json", "setauthorities-at-call.json", "manifests.yaml"} {
		files[name] = filepath.Join("testdata/m21", name)
	}
	for name, from := range files {
		var b []byte
		if err == nil {
			b, err = os.ReadFile(from)
		}
		if err == nil {
			err = os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755)
		}
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, name), b, 0o644)
		}
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "call/topology.json"), topo, 0o644)
	}
	var b []byte
	if err == nil {
		b, err = os.ReadFile("../../media/runjson/testdata/lab-formal.json")
	}
	var r runjson.Run
	if err == nil {
		r, err = runjson.Decode(bytes.NewReader(b))
	}
	if err != nil {
		t.Fatal(err)
	}
	r.Seed = &runjson.Seed{Value: 1797481862}
	rtcp := r.Judgments[0]
	rtcp.ID, rtcp.Kind = "rtcp-1", "rtcp"
	rtcp.MaintenanceSensitive = runjson.Sensitive(rtcp)
	r.Judgments = append(r.Judgments, rtcp)
	for _, id := range append(slices.Clone(m21Kept), "path-drawn") {
		r.Judgments = append(r.Judgments, runjson.Judgment{ID: id, Kind: "path", Result: "holds"})
	}
	return dir, r
}

func TestM21(t *testing.T) {
	result := func(r *runjson.Run, id runjson.ID, result runjson.JudgmentResult) {
		i := slices.IndexFunc(r.Judgments, func(j runjson.Judgment) bool { return j.ID == id })
		r.Judgments[i].Result, r.Judgments[i].Reasons = result, []runjson.Reason{"content/" + runjson.Reason(id) + ": no"}
		r.Judgments[i].EvidenceFrom, r.Judgments[i].EvidenceTo = &r.Start, &r.End
	}
	// edit replaces old in file name of dir, or removes the file if old is "".
	edit := func(dir, name, old, new string) {
		b, err := os.ReadFile(filepath.Join(dir, name))
		switch {
		case err == nil && old == "":
			err = os.Remove(filepath.Join(dir, name))
		case err == nil:
			err = os.WriteFile(filepath.Join(dir, name), []byte(strings.Replace(string(b), old, new, 1)), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name    string
		change  func(dir string, r *runjson.Run)
		verdict runjson.VerdictValue
		results string // of m21-seeded, m21-allocated and m21-set-authority
		reason  string // of the verdict
	}{
		{"holds", func(string, *runjson.Run) {}, "PASS", "holds holds holds", ""},
		{"the seed of another run", func(_ string, r *runjson.Run) { r.Seed.Value = 7 }, "INVALID", "void holds holds",
			"observation-requirement/m21-seeded: manifests.yaml is not what the formal run's seed 7 draws"},
		{"the inventory controlled", func(_ string, r *runjson.Run) { r.Seed.Controls = []runjson.SeedControl{"inventory"} }, "PASS", "holds holds holds", ""},
		{"no bridge capture", func(dir string, _ *runjson.Run) { edit(dir, "call/capture/bridge.pcap", "", "") }, "INVALID", "holds void void",
			"observation-requirement/m21-allocated: open ./capture/bridge.pcap"},
		{"no RelayEpochs", func(dir string, _ *runjson.Run) { edit(dir, "relayepochs-at-call.json", "", "") }, "INVALID", "holds void void",
			"observation-requirement/m21-allocated: open ./relayepochs-at-call.json"},
		{"no ResourceClaims", func(dir string, _ *runjson.Run) { edit(dir, "resourceclaims-at-call.json", "", "") }, "INVALID", "holds void void",
			"observation-requirement/m21-allocated: open ./resourceclaims-at-call.json"},
		{"another device allocated", func(dir string, _ *runjson.Run) {
			edit(dir, "resourceclaims-at-call.json", `"device": "ep-2dd21ac7c0c2b2878d6eb960"`, `"device": "ep-3c75aa47626393b9619de715"`)
		}, "FAIL", "holds fail holds", "content/m21-allocated: ResourceClaim voip-ns1/relay-1-relay was allocated"},
		{"M01 INVALID for its netem", func(_ string, r *runjson.Run) {
			r.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: []runjson.Reason{"execution/netem: the delay on ua-1 was 0 ms"}}
		}, "INVALID", "holds holds holds", "execution/netem: the delay on ua-1 was 0 ms"},
		{"M01 INVALID for its netem and not a candidate", func(dir string, r *runjson.Run) {
			r.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: []runjson.Reason{"execution/netem: the delay on ua-1 was 0 ms"}}
			edit(dir, "setauthorities-at-call.json", `"candidate": true`, `"candidate": false`)
		}, "FAIL", "holds holds fail", "content/m21-set-authority: set-390960 has claim"},
		{"no manifests.yaml", func(dir string, _ *runjson.Run) { edit(dir, "manifests.yaml", "", "") }, "INVALID", "void holds holds",
			"observation-requirement/m21-seeded: open ./manifests.yaml"},
		{"the SetAuthorities filed already", func(_ string, r *runjson.Run) {
			r.Files = append(r.Files, runjson.File{ID: "g2-setauthorities", Kind: "api-snapshot", Path: "g2/setauthorities-at-call.json",
				SHA256: runjson.SHA256(strings.Repeat("ab", 32)), Bytes: 1})
		}, "PASS", "holds holds holds", ""},
		{"no SetAuthorities", func(dir string, _ *runjson.Run) { edit(dir, "setauthorities-at-call.json", "", "") }, "INVALID", "holds holds void",
			"observation-requirement/m21-set-authority: open ./setauthorities-at-call.json"},
		{"another epoch allocated", func(dir string, _ *runjson.Run) {
			edit(dir, "relayepochs-at-call.json", "bd84b48c13d892e0dfbd4010cffde4df", "00000000000000000000000000000000")
		}, "FAIL", "holds fail fail", `content/m21-allocated: the offer has epoch "bd84b48c13d892e0dfbd4010cffde4df"`},
		{"no RelayEpoch of the claim", func(dir string, _ *runjson.Run) {
			edit(dir, "relayepochs-at-call.json", "2b56ae6c-a273-4b82-a384-a0d5e5449128", "u2")
		}, "FAIL", "holds fail void", `content/m21-allocated: 0 RelayEpochs have the offer's claim`},
		{"two RelayEpochs of the claim", func(dir string, _ *runjson.Run) {
			edit(dir, "relayepochs-at-call.json", "e966e3e8-f737-4ea5-94c3-f46d4a505b15", "2b56ae6c-a273-4b82-a384-a0d5e5449128")
		}, "FAIL", "holds fail void", "content/m21-allocated: 2 RelayEpochs have the offer's claim"},
		{"not a candidate", func(dir string, _ *runjson.Run) {
			edit(dir, "setauthorities-at-call.json", `"candidate": true`, `"candidate": false`)
		},
			"FAIL", "holds holds fail", "content/m21-set-authority: set-390960 has claim"},
		{"the offer's journal fails", func(_ string, r *runjson.Run) { result(r, "path-offered", "fail") }, "FAIL", "holds holds holds", "content/path-offered: no"},
		{"rtcp fails", func(_ string, r *runjson.Run) { result(r, "rtcp-1", "fail") }, "PASS", "holds holds holds", ""},
		{"path-drawn fails", func(_ string, r *runjson.Run) { result(r, "path-drawn", "fail") }, "PASS", "holds holds holds", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, r := m21Run(t)
			tc.change(dir, &r)
			m, err := M21(dir, filepath.Join(dir, "call"), r)
			if err != nil {
				t.Fatal(err)
			}
			var ids []runjson.ID
			var results []string
			for _, j := range m.Judgments {
				ids = append(ids, j.ID)
				if strings.HasPrefix(string(j.ID), "m21-") {
					results = append(results, string(j.Result))
				}
			}
			want := []runjson.ID{"m21-seeded", "m21-allocated", "m21-set-authority", "path-offered", "path-relay-log", "path-in-block-ua-a", "path-in-block-ua-b", "pass-ua-a", "pass-ua-b"}
			if m.CaseID != "M21" || !slices.Equal(ids, want) || strings.Join(results, " ") != tc.results {
				t.Errorf("case %s, judgments %v, results %v; want M21, %v, %s", m.CaseID, ids, results, want, tc.results)
			}
			if m.Verdict.Value != tc.verdict || tc.reason != "" && !slices.ContainsFunc(m.Verdict.Reasons, func(n runjson.Reason) bool { return strings.HasPrefix(string(n), tc.reason) }) {
				t.Errorf("verdict %+v, want %s with %q", m.Verdict, tc.verdict, tc.reason)
			}
			if i := slices.IndexFunc(m.Judgments, func(j runjson.Judgment) bool { return j.ID == "m21-allocated" }); tc.name == "holds" &&
				!slices.Contains(m.Judgments[i].Evidence, "g2-resourceclaims") {
				t.Errorf("m21-allocated rests on %v", m.Judgments[i].Evidence)
			}
			if controls := m.Seed.Controls; slices.Contains(controls, "inventory") != (results[0] == "holds") || len(r.Seed.Controls) > 0 && len(controls) > 1 {
				t.Errorf("seed controls %v, want inventory once only when m21-seeded holds", controls)
			}
			for id, name := range map[runjson.ID]string{"g2-manifests": "manifests.yaml", "g2-relayepochs": "relayepochs-at-call.json",
				"g2-resourceclaims": "resourceclaims-at-call.json", "g2-setauthorities": "setauthorities-at-call.json"} {
				n := len(slices.DeleteFunc(slices.Clone(m.Files), func(f runjson.File) bool { return f.ID != id }))
				if _, err := os.Stat(filepath.Join(dir, name)); n != 1 && err == nil || n != 0 && err != nil {
					t.Errorf("%d files %s, want one if %s exists (%v)", n, id, name, err)
				}
			}
			if err := m.Validate(); err != nil {
				t.Errorf("M21's run: %v", err)
			}
		})
	}
}

// TestM21G2 gives M01's run a G2 record. M21 keeps M01's
// path-kamailio-guards unless it holds. Validate takes a record without
// counts only beside that void judgment.
func TestM21G2(t *testing.T) {
	kept := []runjson.ID{"m21-seeded", "m21-allocated", "m21-set-authority", "path-offered", "path-relay-log", "path-in-block-ua-a", "path-in-block-ua-b"}
	for _, tc := range []struct {
		name    string
		counted bool
		guards  runjson.JudgmentResult
		verdict runjson.VerdictValue
		want    []runjson.ID
	}{
		{"counted", true, "holds", "PASS", append(slices.Clone(kept), "pass-ua-a", "pass-ua-b")},
		{"a guard line", true, "fail", "FAIL", append(slices.Clone(kept), "path-kamailio-guards", "pass-ua-a", "pass-ua-b")},
		{"no counts", false, "void", "INVALID", append(slices.Clone(kept), "path-kamailio-guards", "pass-ua-a", "pass-ua-b")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, r := m21Run(t)
			r.Files = append(r.Files, runjson.File{ID: "g2-controlterms", Kind: "api-snapshot", Path: "g2/controlterms-at-call.json",
				SHA256: runjson.SHA256(strings.Repeat("ab", 32)), Bytes: 1})
			r.G2 = &runjson.G2{WitnessSource: "kamailio",
				ExecutorImage: runjson.PodImage{Ref: "localhost/dra-voip/voip-kamailio-executor:8af70056399c", Digest: runjson.ImageID("sha256:" + strings.Repeat("7", 64))},
				UAListSHA256:  runjson.SHA256(strings.Repeat("cd", 32)), SetAuthority: "g2-setauthorities", ControlTerm: "g2-controlterms"}
			guards := runjson.Judgment{ID: "path-kamailio-guards", Kind: "path", Result: tc.guards}
			if tc.counted {
				r.G2.GuardLines, r.G2.Replies403 = map[string]int64{"G2-EVIDENCE-SOURCE": 0, "G2-SHARED-ADDRESS": 0, "G2-UNLISTED-DESTINATION": 0}, new(int64(0))
			} else {
				guards.Reasons = []runjson.Reason{"observation-requirement/path-kamailio-guards: no G2-READY line"}
				guards.EvidenceFrom, guards.EvidenceTo = &r.Start, &r.End
			}
			if tc.guards == "fail" {
				r.G2.GuardLines["G2-SHARED-ADDRESS"] = 1
				guards.Reasons = []runjson.Reason{"content/path-kamailio-guards: the log has 1 G2-SHARED-ADDRESS lines"}
				guards.EvidenceFrom, guards.EvidenceTo = &r.Start, &r.End
				guards.Evidence = []runjson.ID{"g2-controlterms"}
			}
			r.Judgments = append(r.Judgments, guards)
			m, err := M21(dir, filepath.Join(dir, "call"), r)
			if err != nil {
				t.Fatal(err)
			}
			var ids []runjson.ID
			for _, j := range m.Judgments {
				ids = append(ids, j.ID)
			}
			if !slices.Equal(ids, tc.want) || m.Verdict.Value != tc.verdict || m.G2 != r.G2 {
				t.Errorf("judgments %v, verdict %+v, g2 %+v; want %v, %s, M01's g2", ids, m.Verdict, m.G2, tc.want, tc.verdict)
			}
			if err := m.Validate(); err != nil {
				t.Errorf("M21's run: %v", err)
			}
		})
	}
}

func TestM21Errors(t *testing.T) {
	dir, r := m21Run(t)
	r.CaseID = "M20"
	if _, err := M21(dir, filepath.Join(dir, "call"), r); err == nil {
		t.Error("a run of M20: no error")
	}
	r.CaseID = "M01"
	check, unjudged := r, r
	check.Purpose, unjudged.Verdict = "check", nil
	if _, err := M21(dir, filepath.Join(dir, "call"), check); err == nil {
		t.Error("a check run: no error")
	}
	if _, err := M21(dir, filepath.Join(dir, "call"), unjudged); err == nil {
		t.Error("a run not judged: no error")
	}
	r.Judgments = slices.DeleteFunc(r.Judgments, func(j runjson.Judgment) bool { return j.ID == "path-relay-log" })
	if _, err := M21(dir, filepath.Join(dir, "call"), r); err == nil || !strings.Contains(err.Error(), "no judgment path-relay-log") {
		t.Errorf("a run without path-relay-log: error %v", err)
	}
	if _, err := M21(t.TempDir(), "", runjson.Run{CaseID: "M01", Purpose: "formal", Verdict: &runjson.Verdict{}}); err == nil {
		t.Error("no endpointownerships.json: no error")
	}
	r.NotStarted, r.Judgments = []runjson.Reason{"precondition/lab: down"}, nil
	m, err := M21(dir, filepath.Join(dir, "call"), r)
	if err != nil || m.CaseID != "M21" || m.Verdict != r.Verdict || len(m.Judgments) > 0 {
		t.Errorf("a run that did not start: case %s, verdict %+v, judgments %v, error %v; want M21, %+v, none", m.CaseID, m.Verdict, m.Judgments, err, r.Verdict)
	}
}
