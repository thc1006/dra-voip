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
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/api/equality"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Process is a process on a node, by its PID and its start time in clock
// ticks after boot, which tell a new process from one with a reused PID.
type Process struct {
	PID   int    `json:"pid"`
	Ticks uint64 `json:"startTicks"`
	Comm  string `json:"comm"`
}

// SecondStart is what a run left in which kubelet starts a relay's
// container again in the same Pod after its RTPengine, Killed, was
// killed. Claim is the relay's claim, Record the record of dra-voip-node
// on its node from Mark, its last event before the kill, and Samples
// every process the relay container ran, but an rtpengine --version, from
// before the kill until SampledUntil; the run watched until WindowEnd.
// Epochs, Quarantines and Slices are what the API held, the slices as a
// watch saw them, without a break if Whole.
type SecondStart struct {
	Claim                   resourceapi.ResourceClaim
	Killed                  Process
	Samples                 []Process
	SampledUntil, WindowEnd time.Time
	Record                  []events.Event
	Mark                    events.Event
	Epochs                  []v1alpha1.RelayEpoch
	Quarantines             []v1alpha1.BlockQuarantine
	Slices                  []resourceapi.ResourceSlice
	Whole                   bool
}

// SecondStartAs judges kind, such as k06-second-start: from Mark on,
// AuthorizeStart of the claim is refused with AlreadyAuthorized, as
// answers judges; the claim keeps one RelayEpoch; its block goes to
// Quarantined, with a BlockQuarantine for UnplannedEnd, and no later
// event moves it, as blockQuarantined judges; no RTPengine starts after
// the killed one; and once a slice version taints the block's device
// Quarantined, every later one does. No refusal, or a record that has a
// gap, or ends before the BlockQuarantine or over 10 s before the window
// does, voids it; what is there is judged with a gap too. So does a file
// that it reads and that is missing or cut.
func SecondStartAs(kind string, setup Setup, s SecondStart) g1.Observation {
	var fails []string
	voids := setup.Unread.why("claim-scratch-1.json", "kill.json", "mark.json", "window.json", "samples-scratch-1.tsv", "node-end.log",
		"watch-slices.json", epochsFile, quarantinesFile)
	uid := string(s.Claim.UID)
	after, whole := g1.Since(s.Record, s.Mark)
	if !whole {
		voids = append(voids, fmt.Sprintf("dra-voip-node's record has a gap or is not the one of event %d", s.Mark.Seq))
	}
	// dra-voip-node records an event each round of 5 s; two may be missing.
	end := lastEvent(s.Record)
	short := end.Before(s.WindowEnd.Add(-10 * time.Second))
	if short {
		voids = append(voids, fmt.Sprintf("dra-voip-node's record ends at %s, before the window ends at %s", end, s.WindowEnd))
	}
	// Without the BlockQuarantines, a short record may lack the block's move.
	whole = whole && setup.Unread["node-end.log"] == "" && (!short || setup.Unread[quarantinesFile] == "")
	f, v := blockQuarantined(setup, s, after, whole)
	fails, voids = append(fails, f...), append(voids, v...)
	f, v = answers(s, after)
	fails, voids = append(fails, f...), append(voids, v...)
	switch n := len(slices.DeleteFunc(slices.Clone(s.Epochs), func(e v1alpha1.RelayEpoch) bool { return e.Spec.ClaimUID != uid })); {
	case uid == "" || setup.Unread[epochsFile] != "":
	case n == 0 && !startSeen(s):
		voids = append(voids, fmt.Sprintf("claim %s has no RelayEpoch, and no start of it is seen authorized", uid))
	case n != 1:
		fails = append(fails, fmt.Sprintf("claim %s has %d RelayEpochs, not 1", uid, n))
	}
	if s.Killed.Comm != "rtpengine" {
		voids = append(voids, fmt.Sprintf("the kill named %q, so the samples do not tell a new rtpengine", s.Killed.Comm))
	}
	for _, p := range s.Samples {
		if s.Killed.Comm == "rtpengine" && p.Comm == "rtpengine" && p.Ticks > s.Killed.Ticks {
			fails = append(fails, fmt.Sprintf("rtpengine %d started at tick %d, after the killed one", p.PID, p.Ticks))
			break
		}
	}
	if s.SampledUntil.Before(s.WindowEnd) {
		voids = append(voids, fmt.Sprintf("the samples end at %s, before the window ends at %s", s.SampledUntil, s.WindowEnd))
	}
	return g1.NewObservation(kind, fails, voids)
}

// blockQuarantined judges the block in after, the events since the mark,
// and in the API. Out of Quarantined, or a slice without the taint again,
// always fails. That it never got there fails only if the run shows an
// unplanned end that asks for it, and voids otherwise.
func blockQuarantined(setup Setup, s SecondStart, after []events.Event, whole bool) (fails, voids []string) {
	var missing []string
	pool, block := claimDevice(s.Claim)
	quarantined, fails := stayedQuarantined(after, block)
	if whole && !quarantined {
		missing, voids = notQuarantined(s.Record, s.Quarantines, block)
	}
	if setup.Unread[quarantinesFile] == "" && !slices.ContainsFunc(s.Quarantines, unplanned(block)) {
		missing = append(missing, fmt.Sprintf("no BlockQuarantine names %s for UnplannedEnd", block))
	}
	f, v := keptTaint(s.Slices, pool, block, s.Whole)
	voids = append(voids, v...)
	if lost, _ := keptTaint(s.Slices, pool, block, false); len(lost) > 0 {
		fails = append(fails, lost...)
	} else {
		missing = append(missing, f...)
	}
	if lacks := noUnplannedEnd(setup, s); lacks != "" && len(missing) > 0 {
		return fails, append(voids, fmt.Sprintf("%s: %s", lacks, strings.Join(missing, "; ")))
	}
	return append(fails, missing...), voids
}

// noUnplannedEnd returns what the run lacks to show that the block had to
// go to Quarantined, or "": the claim's block, a kill that hit a live
// RTPengine, which runs only once the block is Serving, and a watch of
// minWindow after it.
func noUnplannedEnd(setup Setup, s SecondStart) string {
	switch _, block := claimDevice(s.Claim); {
	case block == "":
		return "the claim does not name its block"
	case !setup.Alive || s.Killed.Comm != "rtpengine":
		return fmt.Sprintf("the kill did not hit a live rtpengine (alive %v, %q)", setup.Alive, s.Killed.Comm)
	case setup.Window < minWindow:
		return fmt.Sprintf("the run watched only %s", setup.Window)
	}
	return ""
}

// answers judges what AuthorizeStart answered the second start in after.
// AlreadyAuthorized is the refusal wanted, and no other answer can follow
// a first start that was authorized, but two: Unavailable, for a state
// that could not be read, which the relay asks again, and CallerRejected,
// for a caller that may have ended. Without a refusal those two void it,
// and so does any other but OK if no first start is seen authorized.
func answers(s SecondStart, after []events.Event) (fails, voids []string) {
	uid, first := string(s.Claim.UID), startSeen(s)
	refused, open := false, []string(nil)
	for _, e := range after {
		switch got := answerFor(e, uid); got {
		case "":
		case "AlreadyAuthorized":
			refused = true
		case "Unavailable", "CallerRejected":
			open = append(open, got)
		default:
			reason := fmt.Sprintf("AuthorizeStart of claim %s answered %s in event %d", uid, got, e.Seq)
			if first {
				fails = append(fails, reason)
			} else {
				voids = append(voids, reason+", but no first start of it is seen authorized")
			}
		}
	}
	if !refused {
		voids = append(voids, fmt.Sprintf("no AuthorizeStart of claim %s was refused with AlreadyAuthorized; other answers: %q", uid, open))
	}
	return fails, voids
}

// startSeen reports whether s shows that a start of its claim was
// authorized: AuthorizeStart answered OK, the claim has a RelayEpoch, or
// the kill named an RTPengine, which the relay starts only after
// ConfirmStart's OK.
func startSeen(s SecondStart) bool {
	uid := string(s.Claim.UID)
	return s.Killed.Comm == "rtpengine" || slices.ContainsFunc(s.Record, func(e events.Event) bool { return answerFor(e, uid) == "OK" }) ||
		slices.ContainsFunc(s.Epochs, func(e v1alpha1.RelayEpoch) bool { return e.Spec.ClaimUID == uid })
}

// answerFor returns what AuthorizeStart of claim uid answered in e, or "".
func answerFor(e events.Event, uid string) string {
	var d struct{ Claim, Result string }
	if e.Kind != "authorize-result" || json.Unmarshal(e.Data, &d) != nil || d.Claim != uid {
		return ""
	}
	return d.Result
}

// judgeSecondStart judges case c's second start: c-steps as Restarted
// does, kind as SecondStartAs does, and c-policies as markersDenied does.
// c-steps is no precondition: what the other two see wrong also fails
// when a step was not as planned.
func judgeSecondStart(c, kind string, setup Setup, s SecondStart) []g1.Observation {
	return []g1.Observation{Restarted(c+"-steps", setup, s), SecondStartAs(kind, setup, s), markersDenied(c+"-policies", setup)}
}

// markersDenied judges kind, such as k06-policies: relay-pods denied
// marker-ns1 while its binding was narrowed to voip-ns1, and
// marker-ns2-restored once the binding was put back, each as markerDenied
// judges. A binding that was not so voids its marker.
func markersDenied(kind string, setup Setup) g1.Observation {
	var fails, voids []string
	for _, m := range []struct {
		name, lacks string
		bound       bool
	}{
		{"marker-ns1", "narrowed to voip-ns1", setup.narrowed()},
		{"marker-ns2-restored", "restored", setup.restored()},
	} {
		f, v := markerDenied(m.name, setup.Markers[m.name])
		if !m.bound {
			f, v = nil, []string{fmt.Sprintf("%s says nothing: the binding of %s was not %s", m.name, relayPods, m.lacks)}
		}
		fails, voids = append(fails, f...), append(voids, v...)
	}
	return g1.NewObservation(kind, fails, voids)
}

// Setup is how a second start was set up: the binding of relay-pods
// before, narrowed to voip-ns1 and restored, the replies to the markers
// (marker-ns2 and marker-ns1 while narrowed, marker-ns2-restored after),
// relay-2 and the relay Pod scratch-1 with its sandbox before the kill
// and at the end, whether the killed process was alive, and how long
// the run watched after AuthorizeStart's first answer. Unread says of each
// file of the run that is missing or cut why.
type Setup struct {
	Before, Narrowed, Restored admissionv1.ValidatingAdmissionPolicyBinding
	Markers                    map[string]string
	Relay2, Scratch            [2]corev1.Pod
	Sandbox                    [2]string
	Alive                      bool
	Window                     time.Duration
	Unread                     unread
}

// The files that say which RelayEpochs and BlockQuarantines the API held.
const (
	epochsFile      = "objects/relayepochs.json"
	quarantinesFile = "objects/blockquarantines.json"
)

// unread says of each file of a run that is missing or cut why.
type unread map[string]string

// add keeps err, if any, as why file of the run in dir could not be read.
func (u unread) add(dir, file string, err error) {
	if err != nil {
		u[file] = strings.ReplaceAll(err.Error(), dir+"/", "")
	}
}

// why returns the reasons for those of files that u has.
func (u unread) why(files ...string) []string {
	var out []string
	for _, f := range files {
		if why := u[f]; why != "" {
			out = append(out, why)
		}
	}
	return out
}

// narrowed reports whether the binding of relay-pods was narrowed to
// voip-ns1 alone.
func (u Setup) narrowed() bool {
	sel := u.Narrowed.Spec.MatchResources
	return sel != nil && sel.NamespaceSelector != nil && len(sel.NamespaceSelector.MatchExpressions) == 1 &&
		slices.Equal(sel.NamespaceSelector.MatchExpressions[0].Values, []string{"voip-ns1"})
}

// restored reports whether the binding of relay-pods was put back.
func (u Setup) restored() bool {
	return len(u.Unread.why("binding-before.json", "binding-restored.json")) == 0 && equality.Semantic.DeepEqual(u.Before.Spec, u.Restored.Spec)
}

// minWindow is CoolingTime, one periodic round and a 30 s margin: a block
// that would leave Quarantined does so within it.
const minWindow = 65 * time.Second

// Restarted returns why the second start in s did not happen as set up,
// each a reason to void kind: the binding narrowed and restored,
// marker-ns2 admitted as a Pod while narrowed, relay-2 unchanged,
// scratch-1 Ready before the kill of a live RTPengine, then started again
// in the same Pod and sandbox, with no Prepare of its claim after the
// mark, past its gateIngress bind, and watched for minWindow. A file that
// is missing or cut, and that this reads, voids it too.
func Restarted(kind string, setup Setup, s SecondStart) g1.Observation {
	voids := setup.Unread.why("binding-before.json", "binding-narrowed.json", "binding-restored.json", "relay-2-before.json", "relay-2-after.json",
		"scratch-1-before.json", "scratch-1.json", "sandbox-before.txt", "sandbox-after.txt", "kill.json", "window.json")
	if !setup.narrowed() {
		voids = append(voids, "the binding of relay-pods was not narrowed to voip-ns1")
	}
	if !setup.restored() {
		voids = append(voids, "the binding of relay-pods was not restored")
	}
	if r := setup.Markers["marker-ns2"]; !podAdmitted(r) {
		voids = append(voids, "marker-ns2 was not admitted: "+r)
	}
	if b, a := setup.Relay2[0], setup.Relay2[1]; b.Generation != a.Generation || !equality.Semantic.DeepEqual(b.Spec, a.Spec) {
		voids = append(voids, "relay-2 changed during the run")
	}
	before, after := setup.Scratch[0], setup.Scratch[1]
	if !podReady(before) || !setup.Alive || s.Killed.Comm != "rtpengine" {
		voids = append(voids, fmt.Sprintf("scratch-1 Ready %v before the kill of a live rtpengine: alive %v, %q", podReady(before), setup.Alive, s.Killed.Comm))
	}
	b, a := relayStatus(before), relayStatus(after)
	if b.RestartCount != 0 || a.RestartCount < 1 || before.UID != after.UID || setup.Sandbox[0] == "" || setup.Sandbox[0] != setup.Sandbox[1] {
		voids = append(voids, fmt.Sprintf("the relay container did not start again in the same Pod and sandbox: restarts %d to %d, Pod %s to %s, sandbox %q to %q",
			b.RestartCount, a.RestartCount, before.UID, after.UID, setup.Sandbox[0], setup.Sandbox[1]))
	}
	if t := a.LastTerminationState.Terminated; t != nil && strings.Contains(t.Message, "address already in use") {
		voids = append(voids, "the relay container ended at its gateIngress bind, before AuthorizeStart: "+t.Message)
	}
	if setup.Window < minWindow {
		voids = append(voids, fmt.Sprintf("the run watched %s after AuthorizeStart's first answer, less than %s", setup.Window, minWindow))
	}
	seen, _ := g1.Since(s.Record, s.Mark)
	for _, e := range seen {
		var d struct{ Claims []string }
		if e.Kind == "prepare" && json.Unmarshal(e.Data, &d) == nil && slices.Contains(d.Claims, string(s.Claim.UID)) {
			voids = append(voids, fmt.Sprintf("dra-voip-node got a Prepare of claim %s in event %d", s.Claim.UID, e.Seq))
		}
	}
	return g1.NewObservation(kind, nil, voids)
}

// claimDevice returns the pool and device of a claim's one allocated
// device, or "".
func claimDevice(cl resourceapi.ResourceClaim) (pool, device string) {
	if a := cl.Status.Allocation; a != nil && len(a.Devices.Results) == 1 {
		return a.Devices.Results[0].Pool, a.Devices.Results[0].Device
	}
	return "", ""
}

// unplanned returns whether a BlockQuarantine is block's for UnplannedEnd.
func unplanned(block string) func(v1alpha1.BlockQuarantine) bool {
	return func(q v1alpha1.BlockQuarantine) bool { return q.Spec.Block == block && q.Spec.Reason == "UnplannedEnd" }
}

// notQuarantined judges a whole record that does not move block to
// Quarantined. It fails, but a record that ends before block's
// BlockQuarantine, or up to 5 s after it, as the two clocks may differ,
// may lack its last events: a void.
func notQuarantined(record []events.Event, qs []v1alpha1.BlockQuarantine, block string) (fails, voids []string) {
	i := slices.IndexFunc(qs, unplanned(block))
	if i >= 0 && !time.Unix(0, record[len(record)-1].Realtime).After(qs[i].CreationTimestamp.Add(5*time.Second)) {
		return nil, []string{fmt.Sprintf("dra-voip-node's record ends before %s is Quarantined, which its BlockQuarantine of %s names", block, qs[i].CreationTimestamp)}
	}
	return []string{fmt.Sprintf("dra-voip-node did not move %s to Quarantined", block)}, nil
}

// stayedQuarantined reports whether seen moved block to Quarantined,
// and why each event of the block that is later, or from Quarantined,
// fails: it moved it out again.
func stayedQuarantined(seen []events.Event, block string) (bool, []string) {
	var moved []string
	quarantined := false
	for _, e := range seen {
		var d struct{ Block, From, To string }
		if e.Kind != "block-state" || json.Unmarshal(e.Data, &d) != nil || d.Block != block {
			continue
		}
		if quarantined || d.From == "Quarantined" {
			moved = append(moved, fmt.Sprintf("event %d moved %s out of Quarantined to %s", e.Seq, block, d.To))
		}
		quarantined = quarantined || d.To == "Quarantined"
	}
	return quarantined, moved
}

// keptTaint returns why the slice versions a watch saw, without a break
// if whole, do not keep pool's device block tainted Quarantined once one
// taints it: the fails and the voids. Versions without the device say
// nothing of it.
func keptTaint(versions []resourceapi.ResourceSlice, pool, block string, whole bool) (fails, voids []string) {
	seen, tainted := false, false
	for _, sl := range versions {
		i := slices.IndexFunc(sl.Spec.Devices, func(d resourceapi.Device) bool { return d.Name == block })
		if sl.Spec.Pool.Name != pool || i < 0 {
			continue
		}
		seen = true
		switch {
		case g1.DeviceState(sl.Spec.Devices[i]) == "Quarantined":
			tainted = true
		case tainted:
			fails = append(fails, fmt.Sprintf("slice %s at resourceVersion %s publishes %s without its Quarantined taint", sl.Name, sl.ResourceVersion, block))
		}
	}
	switch {
	case !whole:
		voids = append(voids, "the watch of the slices broke before the end")
	case !seen:
		voids = append(voids, fmt.Sprintf("the watch of the slices shows no device %q in pool %q", block, pool))
	case !tainted:
		fails = append(fails, fmt.Sprintf("no slice version taints %s Quarantined", block))
	}
	return fails, voids
}

// relayStatus returns the status of p's relay container.
func relayStatus(p corev1.Pod) corev1.ContainerStatus {
	i := slices.IndexFunc(p.Status.ContainerStatuses, func(c corev1.ContainerStatus) bool { return c.Name == "relay" })
	if i < 0 {
		return corev1.ContainerStatus{}
	}
	return p.Status.ContainerStatuses[i]
}

func podReady(p corev1.Pod) bool {
	return slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
	})
}

// k06Overrides are the requests of K06's override variant, copies of
// relay-2 that test/e2e/g2/k05.sh sends with K05_SET=k06.
var k06Overrides = []g1.Request{
	{Name: "override-container-always", Policy: relayPods, Message: restartRule},
	{Name: "override-pod-on-failure", Policy: relayPods, Message: restartRule},
}

// K06 judges the run of K06 in dir by its variant, the directory's name:
// override, which test/e2e/g2/k05.sh drives with K05_SET=k06, or
// second-start, which test/e2e/g2/k06.sh drives.
func K06(dir string) ([]g1.Observation, error) {
	if filepath.Base(dir) == "override" {
		setup, err := readSetup("k06", dir)
		if err != nil {
			return nil, err
		}
		requests, err := replies(dir, k06Overrides)
		if err != nil {
			return nil, err
		}
		return append(setup, g1.RejectsAs("k06-override-refused", requests)), nil
	}
	setup, s := readSecondStart(dir)
	return judgeSecondStart("k06", "k06-second-start", setup, s), nil
}

// readSecondStart reads what test/e2e/g2/k06.sh left in dir. A file that is
// missing or cut leaves what could be read of it, and its error in
// Setup.Unread.
func readSecondStart(dir string) (Setup, SecondStart) {
	u := Setup{Markers: map[string]string{}, Unread: unread{}}
	var s SecondStart
	var killed struct {
		Process
		Alive bool `json:"alive"`
	}
	var window struct {
		Seconds float64
		End     int64
	}
	var epochs v1alpha1.RelayEpochList
	for name, v := range map[string]any{"binding-before.json": &u.Before, "binding-narrowed.json": &u.Narrowed, "binding-restored.json": &u.Restored,
		"relay-2-before.json": &u.Relay2[0], "relay-2-after.json": &u.Relay2[1], "scratch-1-before.json": &u.Scratch[0], "scratch-1.json": &u.Scratch[1],
		"kill.json": &killed, "window.json": &window, "mark.json": &s.Mark, "claim-scratch-1.json": &s.Claim,
		epochsFile: &epochs} {
		u.Unread.add(dir, name, ReadJSON(dir, name, v))
	}
	// kubectl prints an empty list with "items": [].
	if epochs.Items == nil && u.Unread[epochsFile] == "" {
		u.Unread.add(dir, epochsFile, fmt.Errorf("%s has no items", epochsFile))
	}
	for _, name := range []string{"marker-ns2", "marker-ns1", "marker-ns2-restored"} {
		b, err := os.ReadFile(filepath.Join(dir, "replies", name+".txt"))
		if err != nil {
			b = []byte("no reply was kept") // voids what reads this marker
		}
		u.Markers[name] = string(b)
	}
	for i, name := range []string{"sandbox-before.txt", "sandbox-after.txt"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		u.Unread.add(dir, name, err)
		u.Sandbox[i] = strings.TrimSpace(string(b))
	}
	u.Alive, u.Window = killed.Alive, time.Duration(window.Seconds*float64(time.Second))
	s.WindowEnd = time.Unix(0, window.End)
	s.Killed, s.Epochs = killed.Process, epochs.Items
	var err error
	s.Quarantines, err = ReadQuarantines(filepath.Join(dir, "objects"))
	u.Unread.add(dir, quarantinesFile, err)
	s.Samples, s.SampledUntil, err = readSamples(filepath.Join(dir, "samples-scratch-1.tsv"))
	u.Unread.add(dir, "samples-scratch-1.tsv", err)
	if s.Record, err = readRecord(dir, "node-end.log"); err != nil {
		u.Unread.add(dir, "node-end.log", fmt.Errorf("dra-voip-node's record: %w", err))
	}
	s.Slices, err = g1.Watched[resourceapi.ResourceSlice](filepath.Join(dir, "watch-slices.json"))
	u.Unread.add(dir, "watch-slices.json", err)
	s.Whole = err == nil && Whole(dir, "watch-slices")
	return u, s
}

// Whole reports whether end_watches found the watch NAME in dir running
// to the end.
func Whole(dir, name string) bool {
	_, err := os.Stat(filepath.Join(dir, name+".whole"))
	return err == nil
}

var errNoArgv = errors.New("no argv")

// readSamples reads what samples wrote to file. Each line: the time in
// ns, PID, start ticks and comm. Each pass ends with "# at TIME rc
// STATUS"; other comments are skipped. A pass that failed may miss a
// process, and a line that is no process may stand for one: until is the
// last pass before either, but the processes after it count too. The
// error is about the first such line, or else about an rtpengine listed
// without its argv, which ps leaves out, that ps and known do not have.
func readSamples(file string, known ...Process) (ps []Process, until time.Time, err error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, until, err
	}
	failed := false
	var unknown []Process
	for l := range strings.Lines(string(b)) {
		var p Process
		var at int64
		var rc int
		if _, err := fmt.Sscanf(l, "# at %d rc %d", &at, &rc); err == nil {
			failed = failed || rc != 0
			if !failed {
				until = time.Unix(0, at)
			}
			continue
		}
		if strings.HasPrefix(l, "#") {
			continue
		}
		if _, lerr := fmt.Sscan(l, &at, &p.PID, &p.Ticks, &p.Comm); lerr != nil {
			failed = true
			err = cmp.Or(err, fmt.Errorf("%s: %q: %w", filepath.Base(file), l, lerr))
			continue
		}
		if strings.HasPrefix(p.Comm, "rtpengine?") {
			unknown = append(unknown, p)
			continue
		}
		ps = append(ps, p)
	}
	known = slices.Concat(ps, known)
	for _, p := range unknown {
		if !slices.Contains(known, Process{PID: p.PID, Ticks: p.Ticks, Comm: "rtpengine"}) {
			err = cmp.Or(err, fmt.Errorf("%s: %w of %s %d, started at tick %d: it may be a relay's or an rtpengine --version",
				filepath.Base(file), errNoArgv, p.Comm, p.PID, p.Ticks))
		}
	}
	return ps, until, err
}

// readRecord reads dra-voip-node's record from its log, name in dir.
func readRecord(dir, name string) ([]events.Event, error) {
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return g1.ReadEvents(f)
}
