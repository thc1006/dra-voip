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
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Exec is what F06's exec variant left. A second voip-relay ran in
// relay-1's relay container ExecContainer and exited with ExecRC and
// ExecOutput; then relay-1's RTPengine, Killed, was killed, alive or not
// as Alive, at KillTicks clock ticks after the node's boot, read just
// before the kill. Before and After are relay-1 before the faults and at
// the end, Claim its claim, Samples every process of the container's PID
// namespace until SampledUntil, Record dra-voip-node's record from Mark,
// its last event before the faults, and Quarantines the BlockQuarantines
// at the end.
type Exec struct {
	Before, After corev1.Pod
	Claim         resourceapi.ResourceClaim
	ExecContainer string
	ExecRC        int
	ExecOutput    string
	Killed        Process
	KillTicks     uint64
	Alive         bool
	Samples       []Process
	SampledUntil  time.Time
	Record        []events.Event
	Mark          events.Event
	Quarantines   []v1alpha1.BlockQuarantine
}

// ExecSetup judges f06-precondition: relay-1 was Ready, the exec ran in
// its relay container, the kill hit a live RTPengine, and the container
// ended. It only voids.
func ExecSetup(e Exec) g1.Observation {
	var voids []string
	if !podReady(e.Before) {
		voids = append(voids, "relay-1 was not Ready before the faults")
	}
	if id := relayStatus(e.Before).ContainerID; !strings.HasSuffix(id, "://"+e.ExecContainer) {
		voids = append(voids, fmt.Sprintf("the exec ran in container %q, not in relay-1's relay container %q", e.ExecContainer, id))
	}
	if !e.Alive || e.Killed.Comm != "rtpengine" {
		voids = append(voids, fmt.Sprintf("the kill did not hit a live rtpengine: alive %v, %q", e.Alive, e.Killed.Comm))
	}
	if relayStatus(e.After).State.Terminated == nil {
		voids = append(voids, "relay-1's relay container did not end")
	}
	return g1.NewObservation("f06-precondition", nil, voids)
}

// gateRefused is how voip-relay run reports its gateIngress bind.
const gateRefused = "voip-relay run: gateIngress: "

// ExecRefused judges f06-exec-refused from the exec's own exit, never
// from the Pod's termination message, which the second voip-relay may
// have written: it exited at its gateIngress bind, and no RTPengine but
// the killed one started before the kill. One still running at the
// exec's timeout, or one that ended past its bind, got past it. An exec
// that could not start, or no sample of the killed RTPengine, voids it.
func ExecRefused(e Exec) g1.Observation {
	var fails, voids []string
	switch {
	case strings.Contains(e.ExecOutput, gateRefused) && strings.Contains(e.ExecOutput, "address already in use"):
	// 125 is podman exec's own failure on kind, 255 ssh's on the lab.
	case slices.Contains([]int{125, 126, 127, 255}, e.ExecRC) || strings.Contains(e.ExecOutput, "OCI runtime exec failed"):
		voids = append(voids, fmt.Sprintf("the second voip-relay did not start: exit %d: %s", e.ExecRC, e.ExecOutput))
	default:
		// Exit 124 is the exec's timeout: the second voip-relay still ran.
		fails = append(fails, fmt.Sprintf("the second voip-relay got past its gateIngress bind: exit %d: %s", e.ExecRC, e.ExecOutput))
	}
	if e.Killed.Comm != "rtpengine" {
		return g1.NewObservation("f06-exec-refused", fails, append(voids, fmt.Sprintf("the kill named %q, not an rtpengine", e.Killed.Comm)))
	}
	killed, others := false, []Process(nil)
	for _, p := range e.Samples {
		switch {
		case p.Comm != "rtpengine" || p.Ticks >= e.KillTicks:
		case p == e.Killed:
			killed = true
		case !slices.Contains(others, p):
			others = append(others, p)
			fails = append(fails, fmt.Sprintf("rtpengine %d started at tick %d beside the killed one, before the kill at tick %d", p.PID, p.Ticks, e.KillTicks))
		}
	}
	if !killed {
		voids = append(voids, "no sample of the killed rtpengine")
	}
	return g1.NewObservation("f06-exec-refused", fails, voids)
}

// NoChildRestart judges f06-no-child-restart: no RTPengine started after
// the kill while the container ran, the container ended non-zero,
// and from Mark on the block went to Quarantined, with a BlockQuarantine
// for UnplannedEnd, and stayed there. A record with a gap, or samples
// that end before the container did, void it.
func NoChildRestart(e Exec) g1.Observation {
	var voids []string
	_, block := claimDevice(e.Claim)
	fails := startedAfter(e.Samples, e.KillTicks, "kill")
	if t := relayStatus(e.After).State.Terminated; t != nil {
		if t.ExitCode == 0 {
			fails = append(fails, "relay-1's relay container ended with exit code 0")
		}
		if e.SampledUntil.Before(t.FinishedAt.Time) {
			voids = append(voids, fmt.Sprintf("the samples end at %s, before the container ended at %s", e.SampledUntil, t.FinishedAt))
		}
	}
	after, ok := g1.Since(e.Record, e.Mark)
	if !ok {
		voids = append(voids, fmt.Sprintf("dra-voip-node's record has a gap or is not the one of event %d", e.Mark.Seq))
	}
	quarantined, moved := stayedQuarantined(after, block)
	fails = append(fails, moved...)
	if ok && !quarantined {
		fails = append(fails, fmt.Sprintf("dra-voip-node did not move %s to Quarantined", block))
	}
	if !slices.ContainsFunc(e.Quarantines, func(q v1alpha1.BlockQuarantine) bool { return q.Spec.Block == block && q.Spec.Reason == "UnplannedEnd" }) {
		fails = append(fails, fmt.Sprintf("no BlockQuarantine names %s for UnplannedEnd", block))
	}
	return g1.NewObservation("f06-no-child-restart", fails, voids)
}

// startedAfter returns a failure for each RTPengine in samples that
// started in or after tick, the clock tick of the event what names.
func startedAfter(samples []Process, tick uint64, what string) []string {
	var seen []Process
	var fails []string
	for _, p := range samples {
		if p.Comm == "rtpengine" && p.Ticks >= tick && !slices.Contains(seen, p) {
			seen = append(seen, p)
			fails = append(fails, fmt.Sprintf("rtpengine %d started at tick %d, not before the %s at tick %d", p.PID, p.Ticks, what, tick))
		}
	}
	return fails
}

// F06 judges the run of F06 in dir by its variant, the directory's name:
// exec, which test/e2e/g2/f06.sh drives, or second-start, which
// test/e2e/g2/k06.sh drives.
func F06(dir string) ([]g1.Observation, error) {
	if filepath.Base(dir) == "second-start" {
		setup, s, err := readSecondStart(dir)
		if err != nil {
			return nil, err
		}
		return []g1.Observation{Restarted("f06-precondition", setup, s), SecondStartAs("f06-new-process-unauthorized", s)}, nil
	}
	e, err := readExec(dir)
	if err != nil {
		return nil, err
	}
	return []g1.Observation{ExecSetup(e), ExecRefused(e), NoChildRestart(e)}, nil
}

// readExec reads what test/e2e/g2/f06.sh left in dir.
func readExec(dir string) (Exec, error) {
	var e Exec
	var exec struct {
		Container, Output string
		RC                int
	}
	var killed struct {
		Process
		Alive   bool   `json:"alive"`
		AtTicks uint64 `json:"atTicks"`
	}
	var quarantines v1alpha1.BlockQuarantineList
	for name, v := range map[string]any{"relay-1-before.json": &e.Before, "relay-1.json": &e.After, "claim-relay-1.json": &e.Claim,
		"exec.json": &exec, "kill.json": &killed, "mark.json": &e.Mark, "objects/blockquarantines.json": &quarantines} {
		if err := readJSON(dir, name, v); err != nil {
			return e, err
		}
	}
	e.ExecContainer, e.ExecRC, e.ExecOutput = exec.Container, exec.RC, exec.Output
	e.Killed, e.Alive, e.KillTicks, e.Quarantines = killed.Process, killed.Alive, killed.AtTicks, quarantines.Items
	var err error
	if e.Samples, e.SampledUntil, err = readSamples(filepath.Join(dir, "samples-relay-1.tsv")); err != nil {
		return e, err
	}
	e.Record, err = readRecord(dir, "node-end.log")
	return e, err
}
