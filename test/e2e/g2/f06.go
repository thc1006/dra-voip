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
	"os"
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
// before the kill, and KilledAt on its clock. Before and After are
// relay-1 before the faults and at the end, Claim its claim, Samples
// every process of the container's PID namespace but an rtpengine
// --version until SampledUntil, ListedAt and LastPass what lastListed
// gives for them, Record dra-voip-node's record from Mark, its last event
// before the faults, and Quarantines the BlockQuarantines at the end. Cut
// says why Record is not whole, NoSamples why Samples is not, NoList why
// Quarantines were not read, and Missing why the other files were not.
type Exec struct {
	Before, After corev1.Pod
	Claim         resourceapi.ResourceClaim
	ExecContainer string
	ExecRC        int
	ExecOutput    string
	Killed        Process
	KillTicks     uint64
	KilledAt      time.Time
	Alive         bool
	Samples       []Process
	SampledUntil  time.Time
	ListedAt      time.Time
	LastPass      time.Time
	Record        []events.Event
	Mark          events.Event
	Quarantines   []v1alpha1.BlockQuarantine

	Cut, NoSamples, NoList string
	Missing                unread
}

// inRelay1 reports whether the exec ran in relay-1's relay container.
func (e Exec) inRelay1() bool {
	return strings.HasSuffix(relayStatus(e.Before).ContainerID, "://"+e.ExecContainer)
}

// ExecSetup judges f06-steps: relay-1 was Ready, and the exec ran in its
// relay container. It only voids, and hides no failure of the other two.
func ExecSetup(e Exec) g1.Observation {
	voids := e.Missing.why("relay-1-before.json", "exec.json")
	if len(voids) > 0 {
		return g1.NewObservation("f06-steps", nil, voids)
	}
	if !podReady(e.Before) {
		voids = append(voids, "relay-1 was not Ready before the faults")
	}
	if !e.inRelay1() {
		voids = append(voids, fmt.Sprintf("the exec ran in container %q, not in relay-1's relay container %q", e.ExecContainer, relayStatus(e.Before).ContainerID))
	}
	return g1.NewObservation("f06-steps", nil, voids)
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
	var fails []string
	voids := e.Missing.why("exec.json", "kill.json")
	switch {
	case e.Missing["exec.json"] != "":
	case strings.Contains(e.ExecOutput, gateRefused) && strings.Contains(e.ExecOutput, "address already in use"):
	// Exit 124 is the exec's timeout: the second voip-relay still ran.
	case e.ExecRC == 124 || strings.Contains(e.ExecOutput, "holding an epoch"):
		fails = append(fails, fmt.Sprintf("the second voip-relay got past its gateIngress bind: exit %d: %s", e.ExecRC, e.ExecOutput))
	// 125 is podman exec's own failure on kind, 255 ssh's on the lab.
	case slices.Contains([]int{125, 126, 127, 255}, e.ExecRC) || strings.Contains(e.ExecOutput, "OCI runtime exec failed"):
		voids = append(voids, fmt.Sprintf("the second voip-relay did not start: exit %d: %s", e.ExecRC, e.ExecOutput))
	// The end of relay-1's container kills the exec too.
	case !e.Alive && (e.ExecRC == 137 || strings.Contains(e.ExecOutput, "exit code 137")):
		voids = append(voids, fmt.Sprintf("the second voip-relay was killed, and relay-1's RTPengine was gone: exit %d: %s", e.ExecRC, e.ExecOutput))
	// crictl reports a command that ran as "command terminated".
	case strings.Contains(e.ExecOutput, "execing command in container") && !strings.Contains(e.ExecOutput, "command terminated with exit code"):
		voids = append(voids, fmt.Sprintf("crictl did not see how the second voip-relay ended: exit %d: %s", e.ExecRC, e.ExecOutput))
	default:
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
	switch {
	case e.NoSamples != "":
		voids = append(voids, e.NoSamples)
	case !killed:
		voids = append(voids, "no sample of the killed rtpengine")
	}
	return g1.NewObservation("f06-exec-refused", fails, voids)
}

// exitWait is how long after the kill the last sample must be to show a
// container that ran on: just under the 300 s that f06.sh waits.
const exitWait = 290 * time.Second

// quarantineWait is how far past the kill the record reaches at least when
// the block was not quarantined: just under the 120 s that f06.sh waits.
const quarantineWait = 110 * time.Second

// NoChildRestart judges f06-no-child-restart: no RTPengine started after
// the kill while the container ran, the container ended non-zero,
// and from Mark on the block went to Quarantined, with a BlockQuarantine
// for UnplannedEnd, and stayed there. A container whose end the API does
// not show ran on only if a sample exitWait after the kill or later lists
// it and no good pass after that lists nothing. A record with a gap or
// that ends before the BlockQuarantine, a list of the BlockQuarantines that
// was not read, samples that end before the container did, or a kill that
// hit no live RTPengine void it. When the kill named another process, or
// the exec ran in another container than relay-1's before the faults,
// neither the container nor the block had to end. When it found RTPengine
// gone and plannedEnd voids that, neither the exit code nor a block that
// did not go to Quarantined fails it. Without relay-1's claim its block is
// not known, and nothing of the block fails it.
func NoChildRestart(e Exec) g1.Observation {
	var fails []string
	unplaced := e.Missing.why("relay-1-before.json", "exec.json", "kill.json") // the container of the faults is not known
	voids := append(unplaced, e.Missing.why("relay-1.json", "claim-relay-1.json", "mark.json")...)
	noClaim := e.Missing["claim-relay-1.json"] != ""
	_, block := claimDevice(e.Claim)
	if e.Missing["kill.json"] == "" {
		fails = startedAfter(e.Samples, e.KillTicks, "kill")
	}
	after, ok := g1.Since(e.Record, e.Mark)
	quarantined, moved := stayedQuarantined(after, block)
	fails = append(fails, moved...)
	if e.Missing["kill.json"] == "" && (!e.Alive || e.Killed.Comm != "rtpengine") {
		voids = append(voids, fmt.Sprintf("the kill did not hit a live rtpengine: alive %v, %q", e.Alive, e.Killed.Comm))
	}
	id := relayStatus(e.Before).ContainerID
	elsewhere := id != "" && e.ExecContainer != "" && !e.inRelay1()
	if elsewhere {
		voids = append(voids, fmt.Sprintf("the faults were in container %q, not in %q, relay-1's before them", e.ExecContainer, id))
	}
	if elsewhere || len(unplaced) > 0 || e.Killed.Comm != "rtpengine" {
		return g1.NewObservation("f06-no-child-restart", fails, voids)
	}
	named := slices.ContainsFunc(e.Quarantines, unplanned(block))
	var f, v []string
	if !e.Alive && !quarantined && !named {
		// The samples run until f06.sh ends, just after it read the record.
		end := lastEvent(e.Record)
		whole := ok && e.Cut == "" && !end.Before(e.KilledAt.Add(quarantineWait)) && !end.Before(e.LastPass.Add(-10*time.Second))
		f, v = plannedEnd(after, block, whole, e.Before, e.After)
	}
	if t := relayStatus(e.After).State.Terminated; t == nil {
		if e.ListedAt.Before(e.KilledAt.Add(exitWait)) {
			voids = append(voids, fmt.Sprintf("the API does not show the end of relay-1's relay container, and the samples, which end at %s, do not show it running %s after the kill", e.SampledUntil, exitWait))
		} else {
			fails = append(fails, fmt.Sprintf("relay-1's relay container still ran at %s", e.ListedAt))
		}
	} else {
		if t.ExitCode == 0 && len(v) == 0 && (e.Alive || !noClaim) {
			fails = append(fails, "relay-1's relay container ended with exit code 0")
		}
		if e.NoSamples != "" {
			voids = append(voids, e.NoSamples)
		} else if e.SampledUntil.Before(t.FinishedAt.Time) {
			voids = append(voids, fmt.Sprintf("the samples end at %s, before the container ended at %s", e.SampledUntil, t.FinishedAt))
		}
	}
	if !ok {
		voids = append(voids, fmt.Sprintf("dra-voip-node's record has a gap or is not the one of event %d", e.Mark.Seq))
	}
	if e.Cut != "" {
		voids = append(voids, e.Cut)
	}
	if len(v) > 0 {
		return g1.NewObservation("f06-no-child-restart", append(fails, f...), append(voids, v...))
	}
	if e.NoList != "" {
		voids = append(voids, e.NoList)
	}
	if noClaim {
		return g1.NewObservation("f06-no-child-restart", fails, voids)
	}
	// Without the BlockQuarantines, a short record may lack the block's move.
	short := lastEvent(e.Record).Before(e.KilledAt.Add(quarantineWait))
	if ok && !quarantined && e.Cut == "" && (e.NoList == "" || !short) {
		f, v := notQuarantined(e.Record, e.Quarantines, block)
		fails, voids = append(fails, f...), append(voids, v...)
	}
	if !named && e.NoList == "" {
		fails = append(fails, fmt.Sprintf("no BlockQuarantine names %s for UnplannedEnd", block))
	}
	return g1.NewObservation("f06-no-child-restart", fails, voids)
}

// lastListed returns the time of the last process in file, as samples
// wrote it, or the Unix epoch if a good pass after it lists none, and the
// time of the last pass, good or not.
func lastListed(file string) (listed, last time.Time) {
	b, _ := os.ReadFile(file) // readSamples reports the error.
	var at, pass int64
	for l := range strings.Lines(string(b)) {
		var t int64
		var rc int
		if _, err := fmt.Sscanf(l, "# at %d rc %d", &t, &rc); err == nil {
			pass = t
			if rc == 0 && pass > at {
				at = 0
			}
		}
		if !strings.HasPrefix(l, "#") {
			// readSamples reports a bad line.
			var p Process
			var t int64
			if _, err := fmt.Sscan(l, &t, &p.PID, &p.Ticks, &p.Comm); err == nil {
				at = t
			}
		}
	}
	return time.Unix(0, at), time.Unix(0, pass)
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
		setup, s := readSecondStart(dir)
		return judgeSecondStart("f06", "f06-new-process-unauthorized", setup, s), nil
	}
	e := readExec(dir)
	return []g1.Observation{ExecSetup(e), ExecRefused(e), NoChildRestart(e)}, nil
}

// readExec reads what test/e2e/g2/f06.sh left in dir. A file that is missing
// or cut leaves its error in Cut, NoSamples, NoList or Missing.
func readExec(dir string) Exec {
	e := Exec{Missing: unread{}}
	var exec struct {
		Container, Output string
		RC                int
	}
	var killed struct {
		Process
		Alive   bool   `json:"alive"`
		At      int64  `json:"at"`
		AtTicks uint64 `json:"atTicks"`
	}
	for name, v := range map[string]any{"relay-1-before.json": &e.Before, "relay-1.json": &e.After, "claim-relay-1.json": &e.Claim,
		"exec.json": &exec, "kill.json": &killed, "mark.json": &e.Mark} {
		e.Missing.add(dir, name, ReadJSON(dir, name, v))
	}
	e.ExecContainer, e.ExecRC, e.ExecOutput = exec.Container, exec.RC, exec.Output
	e.Killed, e.Alive, e.KillTicks = killed.Process, killed.Alive, killed.AtTicks
	e.KilledAt = time.Unix(0, killed.At)
	var err error
	if e.Quarantines, err = ReadQuarantines(filepath.Join(dir, "objects")); err != nil {
		e.NoList = inRun(dir, err)
	}
	samples := filepath.Join(dir, "samples-relay-1.tsv")
	if e.Samples, e.SampledUntil, err = readSamples(samples); err != nil {
		e.NoSamples = strings.ReplaceAll(err.Error(), dir+"/", "")
	}
	e.ListedAt, e.LastPass = lastListed(samples)
	if e.Record, err = readRecord(dir, "node-end.log"); err != nil {
		e.Cut = "dra-voip-node's record: " + strings.ReplaceAll(err.Error(), dir+"/", "")
	}
	return e
}
