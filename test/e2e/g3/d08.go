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
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Replacement is what hack/demo/handover.sh saw of relay-a while
// dra-voip-node's Pod on its node was replaced: the call through relay-a,
// the time of each mark of the script, and relay-a's identity lines
// before and after. Kept says whether relay-b then got relay-a's block,
// and Conflicts are the conflicts of the records at that time. Stopped is
// the step the script stopped at, or "", and Failed the line before it.
// Next is dra-voip-node's next Pod after the wait for it, nil if not read,
// and Return what was seen of its node meanwhile.
type Replacement struct {
	Relay           string // "" is relay-a
	Call            runjson.Run
	Marks           map[string]time.Time
	Before, After   []string
	Kept            bool
	Conflicts       int
	Stopped, Failed string
	Next            *corev1.Pod
	Return          *g1.Return
	Act             *NodeAct // nil if the script recorded none
}

// identityKinds are the first words of handover.sh's identity lines.
var identityKinds = []string{"epoch", "taints", "relay", "rtpengine", "gate"}

// uaChecks are the smoke checks of a UA's own outputs, by the end of
// their names.
var uaChecks = []string{"pjsua exit", "pjsua prompt", "pjsua destroyed", "recording", "last poll", "wav polls", "recording anchors"}

// named reports whether c's name is one of names, alone or after a UA's
// or a call's name.
func named(c runjson.SmokeCheck, names ...string) bool {
	return slices.ContainsFunc(names, func(n string) bool { return c.Name == n || strings.HasSuffix(c.Name, " "+n) })
}

// unusable reports whether smoke check c failed and says that the call's
// evidence cannot be used: the run, its capture, or a check not judged,
// but for that of Kamailio's log, which says nothing of the packets.
func unusable(c runjson.SmokeCheck) bool {
	lost := c.Name == "run" || c.Name == "link-stats" || strings.HasPrefix(c.Name, "capture ") || named(c, "rtp link type")
	return !c.OK && (lost || c.Error == "not judged" && !named(c, "kamailio log"))
}

// unrecorded reports whether smoke check c failed on a UA's own outputs,
// or could not read Kamailio's log, or not all of it, so that the media
// cannot be judged. The error of a read is that of os.ReadFile.
func unrecorded(c runjson.SmokeCheck) bool {
	unread := named(c, "kamailio log") && (strings.HasPrefix(c.Error, "open ") || strings.HasPrefix(c.Error, "read ") || c.Error == "not judged")
	return !c.OK && (named(c, uaChecks...) || unread)
}

// smokeFailed describes the failed smoke check c.
func smokeFailed(c runjson.SmokeCheck) string {
	return fmt.Sprintf("smoke check %q of the call failed: %s", c.Name, c.Detail+c.Error)
}

// D08Precondition judges d08-precondition: dra-voip-node's Pod was deleted,
// or what else its variant does took place, and dra-voip-node was Ready
// again between the call's NG answer and NG delete.
// One that never was Ready is NodeReady's to judge.
func D08Precondition(r Replacement) g1.Observation {
	marks := []string{"node-delete", "node-ready"}
	if r.neverReady() {
		marks = marks[:1]
	}
	voids := duringCall(r.Call, r.Marks, marks...)
	if r.Act != nil {
		voids = append(voids, r.Act.notDone()...)
	}
	return g1.NewObservation("d08-precondition", nil, voids)
}

// neverReady reports whether the script's wait for the next dra-voip-node
// Pod to be Ready failed.
func (r Replacement) neverReady() bool {
	_, ok := r.Marks["node-not-ready"]
	return ok
}

// The scripts wait readyWait for the next Pod to be Ready. Before that,
// d08lab.sh waits 300 s for it to register, by a clock of whole seconds.
const (
	readyWait    = 120 * time.Second
	registerWait = 299 * time.Second
)

// waited reports whether the wait that found no Ready Pod ran its whole
// time. kubectl wait can end early when it loses the API server.
func (r Replacement) waited() bool {
	end := r.Marks["node-not-ready"]
	if from, ok := r.Marks["node-wait"]; ok {
		return end.Sub(from) >= readyWait
	}
	from, ok := r.Marks["node-delete"]
	return ok && end.Sub(from) >= registerWait
}

// NodeReady judges d08-node-ready: dra-voip-node's next Pod was Ready. It
// fails only when the wait ran its whole time, the Pod's status after it is
// not Ready and r.Return rules the node out as the reason.
func NodeReady(r Replacement) g1.Observation {
	const kind = "d08-node-ready"
	if r.neverReady() {
		var voids []string
		switch {
		case r.Next == nil:
			voids = append(voids, "the status of dra-voip-node's next Pod after the wait for it was not read")
		case podReady(*r.Next) == corev1.ConditionTrue:
			voids = append(voids, "dra-voip-node's next Pod "+r.Next.Name+" is Ready, though the wait for it failed")
		case !r.waited():
			voids = append(voids, "the wait for dra-voip-node's next Pod ended before its time")
		default:
			why := []string{"dra-voip-node's next Pod " + r.Next.Name + " was not Ready when the wait for it ended"}
			gaps := r.Return.Gaps()
			if len(gaps) == 0 {
				return g1.NewObservation(kind, why, nil)
			}
			voids = append(why, gaps...)
		}
		return g1.NewObservation(kind, nil, voids)
	}
	if _, ok := r.Marks["node-ready"]; !ok {
		return g1.NewObservation(kind, nil, []string{"the script did not get to dra-voip-node's next Pod"})
	}
	return g1.NewObservation(kind, nil, nil)
}

// lostEvidence says why call's evidence cannot be used.
func lostEvidence(call runjson.Run) []string {
	if len(call.Smoke) == 0 {
		return []string{"run.json has no smoke check"}
	}
	var why []string
	for _, c := range call.Smoke {
		if unusable(c) {
			why = append(why, smokeFailed(c))
		}
	}
	return why
}

// duringCall says why marks do not all fall between the call's NG answer
// and NG delete, or its first BYE without a delete. A call whose evidence
// lacks one of these because it cannot be used says nothing of the marks;
// lossless is void for it.
func duringCall(call runjson.Run, at map[string]time.Time, marks ...string) []string {
	answer, bye := callTimes(call)
	if (answer.IsZero() || bye.IsZero()) && len(lostEvidence(call)) > 0 {
		return nil
	}
	return outside(answer, bye, at, marks...)
}

// callTimes returns when call had its NG answer and its NG delete, or its
// first BYE without a delete, each zero when it was not seen.
func callTimes(call runjson.Run) (answer, bye time.Time) {
	for _, n := range call.NGRequests {
		switch {
		case n.Command == "answer" && answer.IsZero():
			answer = n.At
		case n.Command == "delete" && bye.IsZero():
			bye = n.At
		}
	}
	// A call cut short may send no delete, which fails its media; its
	// first BYE ends it then.
	if bye.IsZero() {
		bye = firstBYE(call)
	}
	return answer, bye
}

// outside says which of marks do not fall between a call's NG answer and
// its end.
func outside(answer, end time.Time, at map[string]time.Time, marks ...string) (voids []string) {
	for _, m := range marks {
		t, ok := at[m]
		if !ok || answer.IsZero() || t.Before(answer) || !t.Before(end) {
			voids = append(voids, fmt.Sprintf("%s at %s is not within the call from its answer at %s to its end at %s", m, t, answer, end))
		}
	}
	return voids
}

// StateRetained judges d08-state-retained.
func StateRetained(r Replacement) g1.Observation {
	return stateRetained("d08-state-retained", r)
}

// stateRetained is an observation of kind that holds when relay-a had one
// line of each identity kind before the replacement, and the same lines after it. A
// line that is missing after it is no failure when the script stopped
// before it had read them all, or, of the taints, without a Ready
// dra-voip-node to publish them.
func stateRetained(kind string, r Replacement) g1.Observation {
	var fails, voids []string
	_, whole := r.Marks["identity-after"]
	for _, k := range identityKinds {
		other := func(l string) bool { return !strings.HasPrefix(l, k+" ") }
		before, after := slices.DeleteFunc(slices.Clone(r.Before), other), slices.DeleteFunc(slices.Clone(r.After), other)
		if len(before) != 1 {
			voids = append(voids, fmt.Sprintf("%d %s lines before the replacement", len(before), k))
		}
		switch {
		case len(before) == 0: // Nothing to compare with.
		case len(after) == 0 && (!whole || k == "taints" && r.neverReady()):
			voids = append(voids, fmt.Sprintf("no %s line was read after the replacement", k))
		case !slices.Equal(before, after):
			fails = append(fails, fmt.Sprintf("%s had %q before the replacement and %q after", cmp.Or(r.Relay, "relay-a"), before, after))
		}
	}
	return g1.NewObservation(kind, fails, voids)
}

// MediaUnaffected judges d08-media-unaffected: the call was not affected.
func MediaUnaffected(r Replacement) g1.Observation {
	return lossless("d08-media-unaffected", r.Call)
}

// lossless is an observation of kind that holds when no smoke check of
// call's outcome failed, and both directions carried RTP and lost none of
// it end to end. A failed check of a UA's own outputs leaves it void, and so
// does evidence that cannot be used, which then fails only for what a UA of
// a run that worked heard.
func lossless(kind string, call runjson.Run) g1.Observation {
	fails, voids := judgeSmoke(call)
	if len(lostEvidence(call)) > 0 {
		return g1.NewObservation(kind, fails, voids)
	}
	f, v := lostPackets(call, 2)
	return g1.NewObservation(kind, append(fails, f...), append(voids, v...))
}

// LastCall judges d08-call-after: the call in dir through relay-b on
// relay-a's block, and the one beside it when relay-c had one, passed as
// lossless asks. A run on the lab whose g0run did not exit 0 leaves it void.
func LastCall(dir string) g1.Observation {
	const kind = "d08-call-after"
	run := callRun(filepath.Join(dir, "run.json"))
	calls := []runjson.Run{run}
	var fails, voids []string
	if run.CaseID == "crosstalk" {
		// Without its calls, run.json still shows the packets they lost.
		fails, voids = lostPackets(run, 4)
		calls, _ = splitCalls(dir, run)
	}
	if run.Environment == "g0b" {
		exit, err := os.ReadFile(dir + ".exit")
		if err != nil {
			voids = append(voids, err.Error())
		} else if s := strings.TrimSpace(string(exit)); s != "0" {
			voids = append(voids, fmt.Sprintf("g0run exited %q, not 0", s))
		}
	}
	o := g1.NewObservation(kind, fails, voids)
	for _, call := range calls {
		o = worse(o, lossless(kind, call))
	}
	return o
}

// lostPackets says which of call's n directions lost RTP end to end, and
// which loss is not known. None is with a bridge capture that is not whole.
func lostPackets(call runjson.Run, n int) (fails, voids []string) {
	if len(call.Directions) != n {
		voids = append(voids, fmt.Sprintf("the call has %d directions, not %d", len(call.Directions), n))
	}
	for _, d := range call.Directions {
		l := d.Loss.EndToEnd
		switch {
		case l.Unestimable != "" || l.Denominator == 0:
			voids = append(voids, fmt.Sprintf("%s to %s: no loss estimate (%q)", d.From, d.To, l.Unestimable))
		case l.Lost > 0:
			fails = append(fails, fmt.Sprintf("%s to %s lost %d of %d packets", d.From, d.To, l.Lost, l.Denominator))
		}
	}
	if why := lossUnknown(call); why != nil {
		return nil, slices.Concat(voids, fails, why)
	}
	return fails, voids
}

// judgeSmoke says what call's smoke checks fail it for, and what they leave
// void, as lossless takes them.
func judgeSmoke(call runjson.Run) (fails, voids []string) {
	voids = lostEvidence(call)
	lost := len(voids) > 0
	ran := !slices.ContainsFunc(call.Smoke, func(c runjson.SmokeCheck) bool { return c.Name == "run" && !c.OK })
	for _, c := range call.Smoke {
		switch {
		case unrecorded(c):
			voids = append(voids, smokeFailed(c))
		case c.OK || unusable(c):
		case !lost, ran && named(c, "tone", "crosstalk"):
			fails = append(fails, smokeFailed(c))
		}
	}
	return fails, voids
}

// BlockKept judges d08-block-kept: once relay-a ended, relay-b got its
// block, so the block was not quarantined, and no record had a conflict.
// A script that stopped before relay-b's turn leaves it void.
func BlockKept(r Replacement) g1.Observation {
	var fails, voids []string
	// handover.sh's fail lines for a relay-b that did not get the block.
	unplaced := r.Stopped == "relay-a's end" && strings.Contains(r.Failed, "has no device and node")
	untaken := r.Stopped == "relay-b takes the block" && (r.Failed == "relay-b is not Ready" || strings.HasPrefix(r.Failed, "relay-b runs on "))
	switch {
	case r.Kept:
	case unplaced, untaken:
		fails = append(fails, "relay-b did not get relay-a's block after relay-a ended: "+r.Failed)
	case r.Stopped != "":
		voids = append(voids, fmt.Sprintf("handover.sh stopped at %q before relay-b's turn: %s", r.Stopped, r.Failed))
	default:
		voids = append(voids, "no snapshot of relay-b on the block, though handover.sh did not stop")
	}
	if r.Conflicts > 0 {
		fails = append(fails, fmt.Sprintf("the records had %d conflicts", r.Conflicts))
	}
	return g1.NewObservation("d08-block-kept", fails, voids)
}

// d08Files are the files that each observation of D08 is judged from. A
// run.json of the call that cannot be read voids d08-media-unaffected, and
// BlockKept judges a run without 4-relay-b.json.
var d08Files = map[string]g1.Files{
	"d08-precondition":     {Needs: []string{"marks.tsv"}},
	"d08-media-unaffected": {},
	"d08-node-ready":       {Needs: []string{"marks.tsv"}},
	"d08-state-retained":   {Needs: []string{"identity-before.txt", "identity-after.txt"}},
	"d08-block-kept":       {Reads: []string{"summary/4-relay-b.json", "steps.txt"}},
	"d08-node-upgraded":    {Needs: []string{"variant"}, Reads: []string{"helm-rc.txt", "node-image", "node-before.json", "node-step-1.json", "node-step-2.json", "node-after.json"}},
	"d08-blocks-unchanged": {Reads: []string{"relayepochs-before.json", "relayepochs-after.json", "resourceslices-before.json",
		"resourceslices-after.json", "blockquarantines-before.json", "blockquarantines-after.json"}},
	"d08-relay-answered": {Needs: []string{"marks.tsv", "identity-before.txt"}, Reads: []string{"relay-protocol", "node-after.log", "relayepochs-before.json", endLog}},
}

// D08 judges the run of hack/demo/handover.sh in dir.
func D08(dir string) ([]g1.Observation, error) {
	unread := g1.Unread{}
	r := Replacement{Call: callRun(filepath.Join(dir, "call-a", "run.json"))}
	var err error
	r.Marks, err = marks(filepath.Join(dir, "marks.tsv"))
	unread.Note("marks.tsv", err)
	var next corev1.Pod
	if err := readJSON(filepath.Join(dir, "node-pod-after.json"), &next); err == nil && next.Name != "" {
		r.Next = &next
		// Without it NodeReady blames no Pod that is not Ready.
		r.Return, _ = readReturn(dir, next.Spec.NodeName, true)
	}
	// handover.sh takes this snapshot once relay-b is Ready on the block.
	var objects struct {
		Items []struct {
			Kind   string
			Status struct{ Conflicts []json.RawMessage }
		}
	}
	err = readJSON(filepath.Join(dir, "summary", "4-relay-b.json"), &objects)
	kinds := map[string]int{}
	for _, o := range objects.Items {
		kinds[o.Kind]++
		if o.Kind == "EndpointOwnership" {
			r.Conflicts += len(o.Status.Conflicts)
		}
	}
	// relay-b's RelayEpoch is there once it is Ready.
	if records, epochs := kinds["EndpointOwnership"], kinds["RelayEpoch"]; err == nil && (records == 0 || epochs == 0) {
		err = fmt.Errorf("%d EndpointOwnerships and %d RelayEpochs, want one of each at least", records, epochs)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		unread.Note("summary/4-relay-b.json", err)
	}
	r.Kept = err == nil
	steps, err := os.ReadFile(filepath.Join(dir, "steps.txt"))
	unread.Note("steps.txt", err)
	last := ""
	for l := range strings.Lines(string(steps)) {
		l = strings.TrimPrefix(strings.TrimSuffix(l, "\n"), "demo: ")
		if step, ok := strings.CutPrefix(l, "stopped at: "); ok {
			r.Stopped, r.Failed = step, last
		}
		last = l
	}
	r.Act = readAct(dir, r.Marks, unread)
	var obs []g1.Observation
	// One of the two is enough: the other may be what the run lost.
	if exists(dir, "identity-before-relay-c.txt") || r.Call.CaseID == "crosstalk" {
		a, c, err := r.split(filepath.Join(dir, "call-a"))
		obs = a.judge(dir, unread)
		for i, o := range c.judge(dir, unread) {
			obs[i] = worse(obs[i], o)
		}
		// Without its calls, run.json still shows the packets they lost.
		if err != nil {
			lost, _ := lostPackets(r.Call, 4)
			obs[1] = worse(obs[1], g1.NewObservation(obs[1].Kind, lost, nil))
		}
		// The oracle judges the run of both calls, also when it cannot be split.
		obs = append(obs, byOracle("d08-oracle", r.Call))
	} else {
		obs = r.judge(dir, unread)
	}
	obs = append(obs, LastCall(filepath.Join(dir, "call-b")))
	obs[0] = besideFail(obs[0], "d08-during-call", obs[1:])
	return obs, nil
}

// judge reads the identity of r's relay in dir and judges r, with unread
// the other files that could not be read. A file of relay-c stands under
// relay-a's name, which d08Files has.
func (r Replacement) judge(dir string, unread g1.Unread) []g1.Observation {
	unread = maps.Clone(unread)
	suffix := ".txt"
	if r.Relay != "" {
		suffix = "-" + r.Relay + suffix
	}
	for name, lines := range map[string]*[]string{"identity-before": &r.Before, "identity-after": &r.After} {
		b, err := os.ReadFile(filepath.Join(dir, name+suffix))
		unread.Note(name+".txt", err)
		// A script that was stopped may leave part of a line.
		*lines = strings.Split(string(b[:bytes.LastIndexByte(b, '\n')+1]), "\n")
	}
	// Only the first of these depends on when the replacement came.
	obs := []g1.Observation{D08Precondition(r), MediaUnaffected(r), NodeReady(r), StateRetained(r), BlockKept(r)}
	if r.Act != nil {
		obs = append(obs, r.Act.observations(r.Relay, r.Before, r.Marks)...)
	}
	return unread.Judge(d08Files, obs...)
}

// split returns r, whose run in dir had a call through relay-a and one
// through relay-c, as one replacement for each. Which call is whose does
// not matter: both must hold.
func (r Replacement) split(dir string) (a, c Replacement, err error) {
	a, c = r, r
	c.Relay = "relay-c"
	calls, err := splitCalls(dir, r.Call)
	a.Call, c.Call = calls[0], calls[1]
	return a, c, err
}

// splitCalls returns the two calls of run, which is in dir, or two calls
// whose evidence cannot be used and the error.
func splitCalls(dir string, run runjson.Run) ([]runjson.Run, error) {
	call, err := g0a.ReadCall(dir)
	var calls []runjson.Run
	if err == nil {
		calls, err = twoCalls(dir, run, call.Duration)
	}
	if err != nil {
		calls = slices.Repeat([]runjson.Run{{Smoke: []runjson.SmokeCheck{{Name: "run", Error: err.Error()}}}}, 2)
	}
	return calls, err
}

// worse is the worse of a and b, two observations of one kind, with the
// reasons of both.
func worse(a, b g1.Observation) g1.Observation {
	if a.Result == "holds" || b.Result == "fail" {
		a.Result = b.Result
	}
	for _, why := range b.Reasons {
		if !slices.Contains(a.Reasons, why) {
			a.Reasons = append(a.Reasons, why)
		}
	}
	return a
}

// marks reads handover.sh's marks.tsv: a name and seconds since the
// epoch on each line. It returns the marks of the other lines with the
// error of a bad one, such as a last line that was cut.
func marks(file string) (map[string]time.Time, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	out := map[string]time.Time{}
	for l := range strings.Lines(string(b)) {
		name, at, ok := strings.Cut(l, "\t")
		at, whole := strings.CutSuffix(at, "\n")
		sec, perr := strconv.ParseFloat(at, 64)
		if !ok || !whole || perr != nil {
			err = fmt.Errorf("%s: bad line %q", file, l)
			continue
		}
		out[name] = time.Unix(0, int64(sec*1e9)).UTC()
	}
	return out, err
}
