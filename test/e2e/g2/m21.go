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
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/util/yaml"

	"github.com/thc1006/dra-voip/hack/demo/inventory"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
	"github.com/thc1006/dra-voip/test/media/g0a"
	mediag2 "github.com/thc1006/dra-voip/test/media/g2"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// m21Kept are the judgments of M01 that M21 repeats: the offer in the
// relay's journal and log, and the SDP in its block. M21 also keeps G0's
// oracle but M02's rtcp judgments.
var m21Kept = []runjson.ID{"path-offered", "path-relay-log", "path-in-block-ua-a", "path-in-block-ua-b"}

// M21 returns M21's run of the call that r, a judged formal run of M01
// in call, made from the path run in dir: r with case ID M21, no variant,
// m21-seeded, m21-allocated and m21-set-authority, which judge the seed's
// inventory and the cluster's allocation, and the judgments of m21Kept and
// G0's oracle, with the verdict mediag2.Derived gives. M21 keeps r's
// path-kamailio-guards too unless it holds. Its seed controls the
// inventory once m21-seeded holds. A run that did not start or has
// no UAs keeps r's verdict.
func M21(dir, call string, r runjson.Run) (runjson.Run, error) {
	if r.CaseID != "M01" || r.Purpose != "formal" || r.Verdict == nil {
		return runjson.Run{}, fmt.Errorf("run %s is not a judged formal run of M01", r.RunID)
	}
	m := r
	m.CaseID, m.Variant, m.Judgments = "M21", "", nil
	if len(r.NotStarted) > 0 || r.Uncalled() {
		return m, nil
	}
	var eos v1alpha1.EndpointOwnershipList
	var epochs v1alpha1.RelayEpochList
	var sas v1alpha1.SetAuthorityList
	var claims resourceapi.ResourceClaimList
	if err := ReadJSON(dir, "endpointownerships.json", &eos); err != nil {
		return m, err
	}
	have := map[runjson.ID]bool{}
	for _, f := range r.Files {
		have[f.ID] = true
	}
	m.Files = slices.Clone(r.Files)
	unread := map[string]error{}
	for _, in := range []struct {
		p pathFile
		v any
	}{
		{pathFile{"g2-manifests", "api-snapshot", "manifests.yaml"}, nil},
		{pathFile{"g2-relayepochs", "api-snapshot", "relayepochs-at-call.json"}, &epochs},
		{pathFile{"g2-resourceclaims", "api-snapshot", "resourceclaims-at-call.json"}, &claims},
		{pathFile{"g2-setauthorities", "api-snapshot", "setauthorities-at-call.json"}, &sas},
	} {
		b, err := os.ReadFile(filepath.Join(dir, in.p.path))
		if err == nil && in.v != nil {
			err = json.Unmarshal(b, in.v)
		}
		if err != nil {
			unread[in.p.id] = err
			continue
		}
		if have[runjson.ID(in.p.id)] {
			continue
		}
		f, err := keep(call, in.p, b)
		if err != nil {
			return m, err
		}
		m.Files, have[f.ID] = append(m.Files, f), true
	}
	judgment := func(id string, err, void error, evidence ...runjson.ID) runjson.Judgment {
		j := runjson.Judgment{ID: runjson.ID(id), Kind: "path", Result: "holds", EvidenceFrom: &r.Start, EvidenceTo: &r.End}
		for _, e := range evidence {
			if have[e] {
				j.Evidence = append(j.Evidence, e)
			}
		}
		switch {
		case void != nil:
			j.Result, j.Reasons = "void", []runjson.Reason{reason("observation-requirement/"+id, errors.New(g0a.MaskText(dir, void.Error())))}
		case err != nil:
			j.Result, j.Reasons = "fail", []runjson.Reason{reason("content/"+id, err)}
		}
		return j
	}
	seed := seeded(dir, r.Seed, eos.Items)
	m.Judgments = append(m.Judgments, judgment("m21-seeded", nil, seed, "g2-manifests", "g2-endpointownerships"))
	_, relay, offer, unseen := chosenOffer(call)
	var re v1alpha1.RelayEpoch
	var b v1alpha1.BlockEntry
	var err error
	if unseen == nil {
		unseen = errors.Join(unread["g2-relayepochs"], unread["g2-resourceclaims"])
	}
	if unseen == nil {
		re, b, err = allocated(relay, offer, eos.Items, epochs.Items, claims.Items)
	}
	m.Judgments = append(m.Judgments, judgment("m21-allocated", err, unseen, "bridge-pcap", "g2-relayepochs", "g2-resourceclaims", "g2-endpointownerships"))
	unknown := unread["g2-setauthorities"]
	if unknown == nil && re.Name == "" {
		unknown = errors.New("the allocation of the call is not known")
	}
	var missed error
	if unknown == nil {
		missed = registered(re, b, sas.Items)
	}
	m.Judgments = append(m.Judgments, judgment("m21-set-authority", missed, unknown, "g2-setauthorities", "g2-relayepochs", "g2-endpointownerships"))
	kept := m21Kept
	if slices.ContainsFunc(r.Judgments, func(j runjson.Judgment) bool { return j.ID == "path-kamailio-guards" && j.Result != "holds" }) {
		kept = append(slices.Clone(m21Kept), "path-kamailio-guards")
	}
	for _, id := range kept {
		i := slices.IndexFunc(r.Judgments, func(j runjson.Judgment) bool { return j.ID == id })
		if i < 0 {
			return m, fmt.Errorf("run %s has no judgment %s", r.RunID, id)
		}
		m.Judgments = append(m.Judgments, r.Judgments[i])
	}
	for _, j := range r.Judgments {
		if j.Kind != "path" && j.Kind != runjson.JudgmentKind(judge.RTCP) {
			m.Judgments = append(m.Judgments, j)
		}
	}
	if seed == nil && !slices.Contains(r.Seed.Controls, "inventory") {
		s := *r.Seed
		s.Controls = append(slices.Clone(s.Controls), "inventory")
		m.Seed = &s
	}
	m.Verdict = mediag2.Derived(m, r.Verdict, "M21 judgment")
	return m, nil
}

// seeded returns an error unless manifests.yaml in dir, the inventory the
// path run drew and applied, is byte for byte what seed, the formal
// run's, draws for the workers, addresses, machines, enrollment times and
// number of blocks the file names, eos, the cluster's EndpointOwnerships,
// have its blocks, and Drawn holds for eos.
func seeded(dir string, seed *runjson.Seed, eos []v1alpha1.EndpointOwnership) error {
	b, err := os.ReadFile(filepath.Join(dir, "manifests.yaml"))
	if err != nil {
		return err
	}
	applied, err := manifestRecords(b)
	if err != nil {
		return err
	}
	var errs []error
	if seed == nil {
		errs = append(errs, errors.New("the formal run has no seed"))
	} else if again, err := drawAgain(applied, seed.Value); err != nil {
		errs = append(errs, fmt.Errorf("drawing manifests.yaml again: %w", err))
	} else if !bytes.Equal(again, b) {
		errs = append(errs, fmt.Errorf("manifests.yaml is not what the formal run's seed %d draws", seed.Value))
	}
	drawn := map[string][]v1alpha1.BlockEntry{}
	for _, eo := range applied {
		drawn[eo.Name] = eo.Spec.Blocks
	}
	for _, eo := range eos {
		if !slices.Equal(eo.Spec.Blocks, drawn[eo.Name]) {
			errs = append(errs, fmt.Errorf("EndpointOwnership %s does not have the blocks manifests.yaml drew", eo.Name))
		}
		delete(drawn, eo.Name)
	}
	for _, name := range slices.Sorted(maps.Keys(drawn)) {
		errs = append(errs, fmt.Errorf("the cluster has no EndpointOwnership %s, which manifests.yaml drew", name))
	}
	return errors.Join(append(errs, Drawn(eos))...)
}

// manifestRecords returns the EndpointOwnerships of b, a manifests.yaml.
func manifestRecords(b []byte) ([]v1alpha1.EndpointOwnership, error) {
	var eos []v1alpha1.EndpointOwnership
	d := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(b), 4096)
	for {
		var eo v1alpha1.EndpointOwnership
		err := d.Decode(&eo)
		if err == io.EOF {
			return eos, nil
		}
		if err != nil {
			return nil, fmt.Errorf("manifests.yaml: %w", err)
		}
		eos = append(eos, eo)
	}
}

// drawAgain returns the manifests.yaml that seed draws for the workers of
// eos, each with its node, address, machine and enrollment time and the
// first one's number of blocks.
func drawAgain(eos []v1alpha1.EndpointOwnership, seed uint64) ([]byte, error) {
	var nodes, ips, machines []string
	for _, eo := range eos {
		if len(eo.Spec.Owners) != 1 {
			return nil, fmt.Errorf("EndpointOwnership %s has %d owners, want one", eo.Name, len(eo.Spec.Owners))
		}
		o := eo.Spec.Owners[0]
		nodes, ips, machines = append(nodes, o.NodeName), append(ips, eo.Spec.LocalIP), append(machines, o.MachineUUID)
	}
	if len(eos) == 0 {
		return nil, errors.New("no EndpointOwnership")
	}
	again, err := inventory.Ownerships(nodes, ips, machines, len(eos[0].Spec.Blocks), seed, 0, endpoint.AuthorityDRA, time.Time{})
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	var objs []any
	for i, eo := range again {
		eo.Spec.Owners[0].At = eos[i].Spec.Owners[0].At
		objs = append(objs, eo)
	}
	err = inventory.Write(&b, objs...)
	_, _ = fmt.Fprintf(&b, "# seed %d\n", seed)
	return b.Bytes(), err
}

// allocated returns the RelayEpoch of epochs and its block in eos that
// the keys of offer, the call's first offer from Kamailio, name, and an
// error unless the ResourceClaim of claims with that Claim UID was
// allocated that block's device and relay, which took that offer, is the
// block's gate in its set. It reads the allocation from the cluster's
// records only, not from the relay a run drains after the call.
func allocated(relay topology.Relay, offer map[string]string, eos []v1alpha1.EndpointOwnership, epochs []v1alpha1.RelayEpoch, claims []resourceapi.ResourceClaim) (v1alpha1.RelayEpoch, v1alpha1.BlockEntry, error) {
	var re v1alpha1.RelayEpoch
	n := 0
	for _, e := range epochs {
		if e.Spec.ClaimUID == offer["dra-claim-uid"] {
			re, n = e, n+1
		}
	}
	if n != 1 {
		return v1alpha1.RelayEpoch{}, v1alpha1.BlockEntry{}, fmt.Errorf("%d RelayEpochs have the offer's claim %q, want one", n, offer["dra-claim-uid"])
	}
	b, err := BlockOf(eos, re)
	if err != nil {
		return v1alpha1.RelayEpoch{}, b, err
	}
	var errs []error
	if err := claimed(claims, re); err != nil {
		errs = append(errs, err)
	}
	if re.Spec.Epoch != offer["dra-relay-epoch"] {
		errs = append(errs, fmt.Errorf("the offer has epoch %q, RelayEpoch %s has %q", offer["dra-relay-epoch"], re.Name, re.Spec.Epoch))
	}
	if gate := fmt.Sprintf("%s:%d", b.GateIngress.BindIP, b.GateIngress.Port); gate != fmt.Sprintf("%s:%d", relay.IP, relay.NGPort) {
		errs = append(errs, fmt.Errorf("the offer went to %s at %s:%d, not to %s, the gate of block %s", relay.Name, relay.IP, relay.NGPort, gate, b.Name))
	}
	if relay.SetID != int(b.KamailioSetID) || re.Spec.SetID != b.KamailioSetID {
		errs = append(errs, fmt.Errorf("the offer went to set %d, RelayEpoch %s has set %d and block %s set %d", relay.SetID, re.Name, re.Spec.SetID, b.Name, b.KamailioSetID))
	}
	return re, b, errors.Join(errs...)
}

// claimed returns an error unless exactly one of claims has re's Claim
// UID and its allocation has exactly one device of this driver, re's
// block.
func claimed(claims []resourceapi.ResourceClaim, re v1alpha1.RelayEpoch) error {
	i := slices.IndexFunc(claims, func(c resourceapi.ResourceClaim) bool { return string(c.UID) == re.Spec.ClaimUID })
	if i < 0 || slices.ContainsFunc(claims[i+1:], func(c resourceapi.ResourceClaim) bool { return string(c.UID) == re.Spec.ClaimUID }) {
		return fmt.Errorf("not one ResourceClaim has UID %q", re.Spec.ClaimUID)
	}
	var devices []string
	if a := claims[i].Status.Allocation; a != nil {
		for _, r := range a.Devices.Results {
			if r.Driver == endpoint.DriverName {
				devices = append(devices, r.Device)
			}
		}
	}
	if !slices.Equal(devices, []string{re.Spec.Block}) {
		return fmt.Errorf("ResourceClaim %s/%s was allocated %q of %s, not block %s of RelayEpoch %s", claims[i].Namespace, claims[i].Name, devices, endpoint.DriverName, re.Spec.Block, re.Name)
	}
	return nil
}

// registered returns an error unless the SetAuthority of b's set in sas
// is the only one for re's claim, names b's gate as its member and re's
// claim and epoch as its candidate, and the executor read that spec back
// from Kamailio.
func registered(re v1alpha1.RelayEpoch, b v1alpha1.BlockEntry, sas []v1alpha1.SetAuthority) error {
	var errs []error
	var sa *v1alpha1.SetAuthority
	for i, s := range sas {
		switch {
		case s.Spec.SetID == b.KamailioSetID:
			sa = &sas[i]
		case s.Spec.ClaimUID == re.Spec.ClaimUID:
			errs = append(errs, fmt.Errorf("%s of set %d has claim %q too", s.Name, s.Spec.SetID, re.Spec.ClaimUID))
		}
	}
	if sa == nil {
		return errors.Join(append(errs, fmt.Errorf("no SetAuthority has set %d", b.KamailioSetID))...)
	}
	s, st := sa.Spec, sa.Status
	if member := fmt.Sprintf("udp:%s:%d", b.GateIngress.BindIP, b.GateIngress.Port); s.Member != member {
		errs = append(errs, fmt.Errorf("%s has member %q, not %q", sa.Name, s.Member, member))
	}
	if s.ClaimUID != re.Spec.ClaimUID || s.Epoch != re.Spec.Epoch || !s.Candidate {
		errs = append(errs, fmt.Errorf("%s has claim %q, epoch %q, candidate %v; want %q, %q, true", sa.Name, s.ClaimUID, s.Epoch, s.Candidate, re.Spec.ClaimUID, re.Spec.Epoch))
	}
	if st.ReadBack != "Matched" || st.Term != s.Term || st.Revision != s.Revision {
		errs = append(errs, fmt.Errorf("%s read back %q at term %d, revision %d; want Matched at %d, %d", sa.Name, st.ReadBack, st.Term, st.Revision, s.Term, s.Revision))
	}
	return errors.Join(errs...)
}
