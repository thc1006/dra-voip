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

package ng11

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// DeleteDelay judges a run of NG11 whose call hung up before the drain.
func DeleteDelay(dir string) ([]g1.Observation, error) { return judge("delete-delay", dir) }

// Early judges a run of NG11 whose call rang when the drain began.
func Early(dir string) ([]g1.Observation, error) { return judge("early", dir) }

// Tombstone judges a run of NG11 whose first offer had an unknown outcome:
// the gate's own delete and Kamailio's were held until admission closed.
func Tombstone(dir string) ([]g1.Observation, error) { return judge("tombstone", dir) }

// judge judges a run of variant from the files its driver left in dir,
// named as in a gate fault run, and dialogs.log.
func judge(variant, dir string) ([]g1.Observation, error) {
	call, cerr := gatefault.ReadLine(filepath.Join(dir, "x-call-id"))
	epoch, eerr := gatefault.ReadLine(filepath.Join(dir, "r-epoch"))
	relayLog, lerr := os.ReadFile(filepath.Join(dir, "relay-R.log"))
	closed, oerr := gatefault.ReadClosed(relayLog, epoch)
	if err := errors.Join(cerr, eerr, lerr, oerr); err != nil {
		return nil, err
	}
	l := gatefault.Late{Closed: closed, Drained: gatefault.DrainedAt(relayLog, epoch)}
	l.Backend, l.BackendErr = gatefault.CountedBackend(dir)
	samples, derr := dialogs(dir, epoch)
	obs := []g1.Observation{read("ng11-dialogs", dir, derr), held(variant, call, samples, l), released(call, samples, l)}
	if variant == "tombstone" {
		obs = append(obs, tombstone(dir, call, l)...)
	}
	var pod corev1.Pod
	perr := g2.ReadJSON(dir, "relay-pod.json", &pod)
	record, cut, nerr := gatefault.ReadNode(dir, pod)
	quarantines, qerr := g2.ReadQuarantineList(dir, "quarantines.json")
	node, named := allocated(dir)
	if b, err := os.ReadFile(filepath.Join(dir, "r-block")); named == "" && err == nil && bytes.HasSuffix(b, []byte("\n")) {
		named = strings.TrimSpace(string(b)) // a line that does not end may be cut
	}
	obs = append(obs, block(epoch, cmp.Or(node, pod.Spec.NodeName), named, record, quarantines, l.Drained),
		read("ng11-node-log", dir, cmp.Or(perr, nerr, cut)), read("ng11-quarantines", dir, qerr))
	common, err := gatefault.Common(dir, gatefault.Installed(pod))
	return append(append(obs, common...), read("ng11-image-files", dir, errors.Join(perr, err))), nil
}

// allocated returns R's node and block by dir's r-claim.json, or "" for both.
func allocated(dir string) (node, block string) {
	var claim resourceapi.ResourceClaim
	if err := g2.ReadJSON(dir, "r-claim.json", &claim); err != nil {
		return "", ""
	}
	a := claim.Status.Allocation
	if a == nil || len(a.Devices.Results) == 0 {
		return "", ""
	}
	return a.Devices.Results[0].Pool, a.Devices.Results[0].Device
}

// tombstone returns ng11-faults, void when the case's faults did not fire
// as faults.json says or the journal is not whole, and ng11-tombstone.
func tombstone(dir, call string, l gatefault.Late) []g1.Observation {
	const drain, own, kamailio = fault.DrainBeforeClose + " pause", fault.GateOwnDeleteHeld + " hold", fault.GateRequestRead + " pause"
	hits, herr := gatefault.ReadHits(filepath.Join(dir, "fault-hits.log"))
	sorted := slices.Clone(hits)
	if len(sorted) > 3 {
		slices.Sort(sorted[1:3]) // the two deletes come in either order, and then the drain
	}
	var err error
	if want := []string{fault.GateOfferReplyHeld + " delay", own, kamailio, drain}; herr == nil && !slices.Equal(sorted, want) {
		err = fmt.Errorf("fault-hits.log has %q, want %q", hits, want)
	}
	var oerr, jerr error
	l.Hold, oerr = gatefault.ReadHold(filepath.Join(dir, "hold.log"))
	l.Journal, jerr = g2.WholeJournal(filepath.Join(dir, "ng.journal"))
	held := slices.Contains(hits, own) && slices.Contains(hits, kamailio)
	fails, voids := gatefault.Tombstoned(call, "released deletes", l, held)
	return []g1.Observation{read("ng11-faults", dir, errors.Join(herr, err, oerr, jerr)), g1.NewObservation("ng11-tombstone", fails, voids)}
}

// dialogs returns the samples of R's calls in dir's dialogs.log.
func dialogs(dir, epoch string) ([]sample, error) {
	var claim metav1.PartialObjectMetadata
	if err := g2.ReadJSON(dir, "r-claim.json", &claim); err != nil {
		return nil, err
	}
	if claim.UID == "" {
		return nil, errors.New("r-claim.json has no UID")
	}
	b, err := os.ReadFile(filepath.Join(dir, "dialogs.log"))
	if err != nil {
		return nil, err
	}
	return readSamples(b, string(claim.UID), epoch)
}

// read judges kind, void when err says that a file in dir could not be
// read whole.
func read(kind, dir string, err error) g1.Observation {
	var voids []string
	if err != nil {
		voids = append(voids, g0a.MaskText(dir, err.Error()))
	}
	return g1.NewObservation(kind, nil, voids)
}
