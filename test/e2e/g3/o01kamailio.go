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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// o01Workers are the nodes whose relays the variant kamailio ends, with the
// claim of the relay that each gets afterwards.
var o01Workers = map[string]string{"worker-a": "claim-1b.json", "worker-b": "claim-2b.json"}

// o01Kamailio judges the run of o01lab.sh's variant kamailio in dir.
func o01Kamailio(dir string) []g1.Observation {
	at, merr := marks(filepath.Join(dir, "marks.tsv"))
	var before corev1.PodList
	berr := readList(filepath.Join(dir, "kamailio-before.json"), &before)
	pods, perr := readRecords[podEvent](dir, "pods-watch.jsonl")
	pods = slices.DeleteFunc(pods, func(p podEvent) bool {
		// Without before, the new Pod cannot be told from the old one.
		return len(before.Items) != 1 || p.Event.Object.UID == before.Items[0].UID
	})
	var quarantines v1alpha1.BlockQuarantineList
	qerr := readList(filepath.Join(dir, "blockquarantines.json"), &quarantines)
	obs := []g1.Observation{guideWorks(dir), addition{}.callKept(dir, "o01-call-kept", at["cordon"]),
		WaitedForUncordon("Kamailio's new Pod", pods, at["uncordon"], ran(dir, "pods"), errors.Join(berr, perr)),
		NoQuarantine(quarantines, qerr, "worker-a", "worker-b"), callThroughNew(dir, at["uncordon"]), newRelays(dir)}
	voids := kamailioSetup(dir, before, at)
	if err := errors.Join(merr, berr); err != nil {
		voids = append(voids, err.Error())
	}
	return append([]g1.Observation{besideFail(g1.NewObservation("o01-precondition", nil, voids), "o01-setup", obs)}, obs...)
}

// kamailioSetup returns what the run lacks to be one of this variant:
// Kamailio's one Pod was on worker-a, and the first call went on past the
// request to drain.
func kamailioSetup(dir string, before corev1.PodList, at map[string]time.Time) []string {
	var voids []string
	if n := len(before.Items); n != 1 || before.Items[0].Spec.NodeName != "worker-a" {
		voids = append(voids, fmt.Sprintf("Kamailio did not run in one Pod on worker-a before the maintenance, but in %d", n))
	}
	b, err := os.ReadFile(filepath.Join(dir, "call", "until"))
	until, perr := time.Parse(time.RFC3339Nano+"\n", string(b))
	if err := errors.Join(err, perr); err != nil {
		voids = append(voids, err.Error())
	} else if at["drain"].IsZero() || !until.After(at["drain"]) {
		voids = append(voids, fmt.Sprintf("the call was to end at %s, not known to be after the drain at %s", until, at["drain"]))
	}
	return voids
}

// callThroughNew judges o01-call-after: the call after Kamailio's restart
// began after the uncordon and passed through the block of relay-1b, and
// both UAs ended it as their scripts say.
func callThroughNew(dir string, uncordon time.Time) g1.Observation {
	call := filepath.Join(dir, "call-after")
	p, err := readProbe(call)
	m, merr := claimMedia(filepath.Join(dir, "claim-1b.json"), filepath.Join(dir, "record-after.json"))
	steps, serr := labSteps(filepath.Join(call, probeCaller))
	var fails, voids []string
	for _, err := range []error{err, merr, serr} {
		if err != nil {
			voids = append(voids, err.Error())
		}
	}
	var began time.Time
	if len(steps) > 0 {
		began = steps[0].Start
	}
	if uncordon.IsZero() || !began.After(uncordon) {
		voids = append(voids, fmt.Sprintf("the call began at %s, not known to be after the uncordon at %s", began, uncordon))
	}
	for _, ua := range []string{probeCaller, probeCallee} {
		if b, _ := os.ReadFile(filepath.Join(call, ua, "out", "exit-status")); string(b) == "1\n" {
			fails = append(fails, ua+" did not end the call as its script says")
		}
	}
	switch {
	case err != nil:
	case p.Passed.IsZero():
		fails = append(fails, "the call did not have media both ways")
	case merr == nil && (!m.has(p.To[0]) || !m.has(p.To[1])):
		fails = append(fails, fmt.Sprintf("the media went to %s and %s, not to relay-1b's block at %+v", p.To[0], p.To[1], m))
	}
	return g1.NewObservation("o01-call-after", fails, voids)
}

// claimMedia returns where the relay of the claim in file takes media, from
// its block in the EndpointOwnership in record.
func claimMedia(file, record string) (Media, error) {
	var claim resourceapi.ResourceClaim
	var eo v1alpha1.EndpointOwnership
	if err := errors.Join(readJSON(file, &claim), readJSON(record, &eo)); err != nil {
		return Media{}, err
	}
	if a := claim.Status.Allocation; a != nil && len(a.Devices.Results) > 0 {
		for _, b := range eo.Spec.Blocks {
			if b.Name == a.Devices.Results[0].Device {
				return ParseMedia(fmt.Sprintf("%s:%d-%d", b.AdvertisedIP, b.MediaFirst, b.MediaLast))
			}
		}
	}
	return Media{}, fmt.Errorf("the claim in %s has no block of %s", file, record)
}

// newRelays judges o01-relays: each worker has the relay asked for after the
// restart, registered in the incarnation in which Kamailio is open at the
// end of the run.
func newRelays(dir string) g1.Observation {
	var epochs v1alpha1.RelayEpochList
	var terms v1alpha1.ControlTermList
	var fails, voids []string
	err := readList(filepath.Join(dir, "controlterms.json"), &terms)
	var term v1alpha1.ControlTermStatus
	for _, t := range terms.Items {
		if t.Name == "kamailio-0" {
			term = t.Status
		}
	}
	now := term.FenceAck.Incarnation
	if err != nil || now == "" {
		voids = append(voids, fmt.Sprintf("the ControlTerm kamailio-0 has no incarnation: %v", err))
	}
	switch term.Admission {
	case "Open":
	case "Closed", "ClosedUnconfirmed":
		fails = append(fails, fmt.Sprintf("Kamailio is %s: %s", term.Admission, term.AdmissionReason))
	default:
		voids = append(voids, fmt.Sprintf("the ControlTerm kamailio-0 has the admission %q", term.Admission))
	}
	if err := readList(filepath.Join(dir, "relayepochs.json"), &epochs); err != nil {
		return g1.NewObservation("o01-relays", fails, append(voids, err.Error()))
	}
	for node, file := range o01Workers {
		var claim resourceapi.ResourceClaim
		if err := readJSON(filepath.Join(dir, file), &claim); err != nil {
			voids = append(voids, err.Error())
			continue
		}
		i := slices.IndexFunc(epochs.Items, func(re v1alpha1.RelayEpoch) bool { return claim.UID != "" && re.Spec.ClaimUID == string(claim.UID) })
		if i < 0 {
			voids = append(voids, fmt.Sprintf("no RelayEpoch of claim %q of %s", claim.UID, file))
			continue
		}
		re := epochs.Items[i]
		if re.Spec.Node != node {
			fails = append(fails, fmt.Sprintf("the relay of %s is on %s, not on %s", file, re.Spec.Node, node))
		}
		if k := re.Status.Kamailio; !k.Registered {
			fails = append(fails, fmt.Sprintf("the relay of %s is not registered", file))
		} else if now != "" && k.Token != now {
			fails = append(fails, fmt.Sprintf("the relay of %s is registered in incarnation %q, not %q", file, k.Token, now))
		}
	}
	return g1.NewObservation("o01-relays", fails, voids)
}
