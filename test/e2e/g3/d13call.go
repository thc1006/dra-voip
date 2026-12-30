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
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// judgeCheck is g1's judge of a check; tests replace it, since it analyzes
// a run's captures.
var judgeCheck = g1.JudgeCheck

// D13Call judges the run of test/e2e/g3/d13call.sh in dir: the transfer of
// worker-a's record to worker-c, and M01's call through worker-c after it.
func D13Call(dir string) ([]g1.Observation, error) {
	var voids []string
	stopped, err := readLine(filepath.Join(dir, "stopped-at"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		voids = append(voids, err.Error())
	}
	var fence struct {
		Stopped time.Time
		Check   string
	}
	if err := readJSON(filepath.Join(dir, "fence.json"), &fence); err != nil {
		voids = append(voids, err.Error())
	} else if fence.Stopped.IsZero() {
		return []g1.Observation{g1.NewObservation("d13-call-precondition", nil, []string{"the fence did not stop worker-a"})}, nil
	} else if fence.Check != "" {
		return []g1.Observation{g1.NewObservation("d13-call-precondition", nil, []string{"the record does not prove the fence: " + fence.Check})}, nil
	}
	return []g1.Observation{callTransfer(dir, stopped, voids), callThroughC(filepath.Join(dir, "call"), stopped)}, nil
}

// readLine returns the one line of the file.
func readLine(file string) (string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	line, whole := strings.CutSuffix(string(b), "\n")
	if !whole || line == "" {
		return "", fmt.Errorf("%s is empty or cut", file)
	}
	return line, nil
}

// callTransfer judges d13-call-transfer: each step of the transfer
// succeeded, each block of the record before it had a TransferInit
// BlockQuarantine and is Retired, the record's last owner is worker-c's
// machine, and relay-2 has a block added since. stopped is the step that did
// not succeed, if any, and voids what was not read yet.
func callTransfer(dir, stopped string, voids []string) g1.Observation {
	var fails []string
	if stopped != "" && stopped != "relay" {
		fails = append(fails, "the transfer stopped at "+stopped)
	}
	read := func(name string, v any) bool {
		err := readJSON(filepath.Join(dir, name), v)
		if err != nil {
			voids = append(voids, err.Error())
		}
		return err == nil
	}
	if out, err := readLine(filepath.Join(dir, "transfer.txt")); err != nil {
		voids = append(voids, err.Error())
	} else if !strings.HasPrefix(out, "transferred ") {
		fails = append(fails, fmt.Sprintf("the transfer got %q", out))
	}
	var before, end v1alpha1.EndpointOwnership
	var quarantines v1alpha1.BlockQuarantineList
	var workerC []lab.VMRecord
	hasBefore, hasEnd := read("record-before.json", &before), read("record-end.json", &end)
	if hasBefore && len(before.Spec.Blocks) == 0 {
		voids = append(voids, "record-before.json has no block")
	}
	if err := readList(filepath.Join(dir, "blockquarantines.json"), &quarantines); err != nil {
		voids = append(voids, err.Error())
	} else {
		for _, b := range before.Spec.Blocks {
			if !slices.ContainsFunc(quarantines.Items, func(q v1alpha1.BlockQuarantine) bool {
				return q.Spec.Node == "worker-a" && q.Spec.Block == b.Name && q.Spec.Reason == "TransferInit"
			}) {
				fails = append(fails, b.Name+" has no TransferInit BlockQuarantine")
			}
		}
	}
	for _, b := range before.Spec.Blocks {
		if hasEnd && !slices.ContainsFunc(end.Status.RetiredBlocks, func(r v1alpha1.RetiredBlock) bool { return r.Name == b.Name }) {
			fails = append(fails, b.Name+" is not Retired")
		}
	}
	switch owners := end.Spec.Owners; {
	case !read("worker-c.json", &workerC) || !hasEnd:
	case len(workerC) != 1 || workerC[0].UUID == "":
		voids = append(voids, "worker-c.json names no machine")
	case len(owners) == 0 || !strings.EqualFold(owners[len(owners)-1].MachineUUID, workerC[0].UUID):
		fails = append(fails, fmt.Sprintf("the record's owners are %+v, the last not worker-c's machine %s", owners, workerC[0].UUID))
	}
	if stopped != "" {
		return g1.NewObservation("d13-call-transfer", fails, voids)
	}
	var pod corev1.Pod
	var epochs v1alpha1.RelayEpochList
	read("pod.json", &pod)
	read("call-relayepochs.json", &epochs)
	i := slices.IndexFunc(epochs.Items, func(re v1alpha1.RelayEpoch) bool { return re.Spec.PodUID == string(pod.UID) })
	if i < 0 {
		voids = append(voids, "call-relayepochs.json has no epoch of the Pod in pod.json")
	} else if _, err := g2.BlockOf([]v1alpha1.EndpointOwnership{before}, epochs.Items[i]); err == nil {
		fails = append(fails, "relay-2 has "+epochs.Items[i].Spec.Block+", a block from before the transfer")
	} else if _, err := g2.BlockOf([]v1alpha1.EndpointOwnership{end}, epochs.Items[i]); err != nil && hasEnd {
		fails = append(fails, "relay-2: "+err.Error())
	}
	return g1.NewObservation("d13-call-transfer", fails, voids)
}

// callThroughC judges d13-call: relay-2 on worker-c became a candidate, and
// the call in dir passes M01's oracle. stopped is the step of the transfer
// that did not succeed, if any.
func callThroughC(dir, stopped string) g1.Observation {
	kind := "d13-call"
	switch stopped {
	case "":
	case "relay":
		return g1.NewObservation(kind, []string{"relay-2 on worker-c did not become a candidate"}, nil)
	default:
		return g1.NewObservation(kind, nil, []string{"no call was placed: the transfer stopped at " + stopped})
	}
	r, fails, voids := judgeM01(dir)
	if len(voids) == 0 && !slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.ID == "tap-lm-worker-c-pcap" }) {
		fails, voids = nil, []string{"the call has no capture of worker-c's tap"}
	}
	return g1.NewObservation(kind, fails, voids)
}

// judgeM01 judges the call in dir, a check of M01, by the approved oracle
// that its run.json names. It passes when there are no fails and no voids.
func judgeM01(dir string) (r runjson.Run, fails, voids []string) {
	r, err := judgeCheck(dir)
	switch {
	case err != nil:
		voids = []string{fmt.Sprintf("the call was not judged: %v", err)}
	case len(r.NotStarted) > 0:
		voids = []string{fmt.Sprintf("the call did not start: %q", r.NotStarted)}
	case r.CaseID != "M01":
		voids = []string{fmt.Sprintf("the call is %s's, want M01's", r.CaseID)}
	case r.Verdict.Value == "FAIL":
		fails = []string{fmt.Sprintf("the call failed: %q", r.Verdict.Reasons)}
	case r.Verdict.Value != "PASS":
		voids = []string{fmt.Sprintf("the call is %s: %q", r.Verdict.Value, r.Verdict.Reasons)}
	}
	return r, fails, voids
}
