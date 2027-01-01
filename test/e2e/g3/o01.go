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
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// podEvent is a watch event of a Pod and when jq read it, in seconds.
type podEvent struct {
	At    float64
	Event struct{ Object corev1.Pod }
}

// seconds is t as a time of the driver's host.
func seconds(t float64) time.Time { return time.Unix(0, int64(t*1e9)).UTC() }

// WaitedForUncordon judges o01-waited: the watch saw pod, whose events are
// pods, without a node before the uncordon began, and with one only after it.
func WaitedForUncordon(pod string, pods []podEvent, uncordon time.Time, whole bool, err error) g1.Observation {
	var fails, voids []string
	waited, placed := false, false
	for _, p := range pods {
		at := seconds(p.At)
		if p.Event.Object.Spec.NodeName == "" {
			waited = waited || at.Before(uncordon)
			continue
		}
		if !placed && !uncordon.IsZero() && at.Before(uncordon) {
			fails = append(fails, fmt.Sprintf("%s was placed at %s, before the uncordon at %s", pod, at, uncordon))
		}
		placed = true
	}
	switch {
	case uncordon.IsZero():
		voids = append(voids, "the run did not get to the uncordon")
	case !whole:
		voids = append(voids, "the watch of "+pod+" did not run throughout")
	case !waited:
		voids = append(voids, "the watch did not see "+pod+" without a node before the uncordon")
	case !placed && err == nil:
		fails = append(fails, pod+" got no node after the uncordon")
	}
	if err != nil {
		voids = append(voids, err.Error())
	}
	return g1.NewObservation("o01-waited", fails, voids)
}

// NoQuarantine judges o01-blocks-kept: the maintenance left no block of
// nodes quarantined.
func NoQuarantine(l v1alpha1.BlockQuarantineList, err error, nodes ...string) g1.Observation {
	if err != nil {
		return g1.NewObservation("o01-blocks-kept", nil, []string{err.Error()})
	}
	var fails []string
	for _, q := range l.Items {
		if slices.Contains(nodes, q.Spec.Node) {
			fails = append(fails, fmt.Sprintf("block %s was quarantined: %s", q.Spec.Block, q.Spec.Reason))
		}
	}
	return g1.NewObservation("o01-blocks-kept", fails, nil)
}

// oracleCall judges the call in dir's directory name as lossless does,
// under kind, and returns its run.
func oracleCall(dir, name, kind string) (g1.Observation, runjson.Run) {
	var run runjson.Run
	if err := readJSON(filepath.Join(dir, name, "run.json"), &run); err != nil {
		return g1.NewObservation(kind, nil, []string{err.Error()}), run
	}
	return lossless(kind, run), run
}

// throughRelays judges o01-relays: each of calls went to the set that the
// RelayEpoch of its claim, in the file that calls names, has on node, and
// call-after began after from.
func throughRelays(dir, node string, calls map[string]string, from time.Time) g1.Observation {
	var fails, voids []string
	for name, file := range calls {
		var claim resourceapi.ResourceClaim
		var epochs v1alpha1.RelayEpochList
		set, err := callSet(dir, name)
		if err := errors.Join(err, readJSON(filepath.Join(dir, file), &claim), readJSON(filepath.Join(dir, name+"-relayepochs.json"), &epochs)); err != nil {
			voids = append(voids, err.Error())
			continue
		}
		i := slices.IndexFunc(epochs.Items, func(re v1alpha1.RelayEpoch) bool { return claim.UID != "" && re.Spec.ClaimUID == string(claim.UID) })
		if i < 0 {
			voids = append(voids, fmt.Sprintf("no RelayEpoch of claim %q of %s before %s", claim.UID, file, name))
			continue
		}
		if re := epochs.Items[i].Spec; int(re.SetID) != set || re.Node != node {
			fails = append(fails, fmt.Sprintf("%s went to set %d, not to set %d of its relay on %s, or that relay is not on %s", name, set, re.SetID, re.Node, node))
		}
	}
	var after runjson.Run
	if err := readJSON(filepath.Join(dir, "call-after", "run.json"), &after); err != nil {
		voids = append(voids, err.Error())
	} else if from.IsZero() || after.Start.Before(from) {
		voids = append(voids, fmt.Sprintf("call-after began at %s, not known to be after %s", after.Start, from))
	}
	return g1.NewObservation("o01-relays", fails, voids)
}

// ran reports whether o01lib.sh's watch of resource ran until unwatch.
func ran(dir, resource string) bool {
	_, err := os.Stat(filepath.Join(dir, resource+"-whole"))
	return err == nil
}

// O01 judges the run of o01lab.sh in dir, the directory of its variant.
func O01(dir string) ([]g1.Observation, error) {
	if guideSteps[filepath.Base(dir)] == nil {
		return nil, fmt.Errorf("O01 has no variant %q", filepath.Base(dir))
	}
	switch filepath.Base(dir) {
	case "retire":
		return o01Retire(dir), nil
	case "kamailio":
		return o01Kamailio(dir), nil
	case "unregistered":
		return o01Unregistered(dir), nil
	}
	at, merr := marks(filepath.Join(dir, "marks.tsv"))
	pods, perr := readRecords[podEvent](dir, "pods-watch.jsonl")
	pods = slices.DeleteFunc(pods, func(p podEvent) bool { return p.Event.Object.Name != "relay-w" })
	var quarantines v1alpha1.BlockQuarantineList
	qerr := readList(filepath.Join(dir, "blockquarantines.json"), &quarantines)
	kept, call := oracleCall(dir, "call", "o01-call-kept")
	after, _ := oracleCall(dir, "call-after", "o01-call-after")
	obs := []g1.Observation{guideWorks(dir), kept, WaitedForUncordon("relay-w", pods, at["uncordon"], ran(dir, "pods"), perr),
		NoQuarantine(quarantines, qerr, "worker-a"), after,
		throughRelays(dir, "worker-a", map[string]string{"call": "claim-1.json", "call-after": "claim-w.json"}, at["uncordon"])}
	voids := duringCall(call, at, "cordon", "drain")
	if merr != nil {
		voids = append(voids, merr.Error())
	}
	pre := g1.NewObservation("o01-precondition", nil, voids)
	return append([]g1.Observation{besideFail(pre, "o01-setup", obs)}, obs...), nil
}
