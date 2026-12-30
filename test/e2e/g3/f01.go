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
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Killed is what F01's run saw: the calls of ua-a through relay-1, which
// is relay-a, and of ua-c through relay-2, which is relay-b, with their
// capture; the marks before and after the kill of relay-a's RTPengine;
// the RTPengine PIDs found in relay-a; the event record of their node, and
// in Unread why it may lack events; the blocks of relay-a and relay-b; each version of relay-a's
// namespace's Pods from before the calls (Whole when the watch ran
// throughout); and at the end, the end reason of relay-a's RelayEpoch
// and the BlockQuarantines.
type Killed struct {
	Calls          runjson.Run
	UDPs           []capture.UDP
	Marks          map[string]time.Time
	RTPengines     int
	Record         []events.Event
	Unread         error
	BlockA, BlockB string
	Pods           []corev1.Pod
	Whole          bool
	EndReason      string
	Quarantines    []v1alpha1.BlockQuarantine
}

// stopWait is how long relay-a's media may go on after the kill returned.
const stopWait = 500 * time.Millisecond

// lastFromRelay returns when relay-1 last sent RTP to ua, and whether it
// sent any before t.
func (k Killed) lastFromRelay(ua string, t time.Time) (time.Time, bool) {
	var ip netip.Addr
	for _, u := range k.Calls.UAs {
		for _, a := range u.Argv {
			if s, ok := strings.CutPrefix(a, "--ip-addr="); ok && u.Name == runjson.Name(ua) {
				ip, _ = netip.ParseAddr(s)
			}
		}
	}
	port := 0
	for _, p := range k.Calls.Resolved.RelayPorts {
		if p.Relay == "relay-1" && p.UA == ua && p.Component == "rtp" {
			port = p.Port
		}
	}
	var last time.Time
	before := false
	for _, u := range k.UDPs {
		if int(u.Src.Port()) == port && u.Dst.Addr() == ip {
			last, before = u.At, before || u.At.Before(t)
		}
	}
	return last, before
}

// F01Precondition judges f01-precondition: the driver found an RTPengine
// in relay-a and killed it.
func F01Precondition(k Killed) g1.Observation {
	var voids []string
	if k.Marks["kill"].IsZero() || k.Marks["killed"].IsZero() {
		voids = append(voids, "no kill and killed marks")
	}
	if k.RTPengines == 0 {
		voids = append(voids, "relay-a had no RTPengine process to kill")
	}
	return g1.NewObservation("f01-precondition", nil, voids)
}

// KillInCalls judges f01-kill: the kill came after both relays answered
// and before either deleted a call. A capture that is not whole gives no
// NG requests and voids it.
func KillInCalls(k Killed) g1.Observation {
	var voids []string
	kill, killed := k.Marks["kill"], k.Marks["killed"]
	answered := map[string]bool{}
	for _, n := range k.Calls.NGRequests {
		switch {
		case n.Command == "answer" && n.At.Before(kill):
			answered[n.Relay] = true
		case n.Command == "delete" && n.At.Before(killed):
			voids = append(voids, fmt.Sprintf("%s got a delete at %s, before the kill ended at %s", n.Relay, n.At, killed))
		}
	}
	for _, r := range []string{"relay-1", "relay-2"} {
		if !answered[r] {
			voids = append(voids, r+" answered no call before the kill")
		}
	}
	return g1.NewObservation("f01-kill", nil, voids)
}

// OneRTPengine judges f01-one-rtpengine: relay-a had one RTPengine before
// the kill.
func OneRTPengine(k Killed) g1.Observation {
	var fails, voids []string
	switch {
	case k.RTPengines == 0:
		voids = append(voids, "relay-a had no RTPengine process before the kill")
	case k.RTPengines > 1:
		fails = append(fails, fmt.Sprintf("relay-a had %d RTPengine processes before the kill, not 1", k.RTPengines))
	}
	return g1.NewObservation("f01-one-rtpengine", fails, voids)
}

// MediaStopped judges f01-media-stopped: relay-a sent RTP to both sides
// before the kill, and to neither later than stopWait after the kill
// returned.
func MediaStopped(k Killed) g1.Observation {
	var fails []string
	voids := lostEvidence(k.Calls)
	for _, ua := range []string{"ua-a", "ua-b"} {
		last, before := k.lastFromRelay(ua, k.Marks["kill"])
		if !before {
			voids = append(voids, "the capture has no RTP from relay-a to "+ua+" before the kill")
		}
		if last.After(k.Marks["killed"].Add(stopWait)) {
			fails = append(fails, fmt.Sprintf("relay-a sent RTP to %s at %s, after the kill ended at %s", ua, last, k.Marks["killed"]))
		}
	}
	return g1.NewObservation("f01-media-stopped", fails, voids)
}

// wrongPacket matches the errors of the smoke checks that name a wrong
// packet in the capture, which no packet that it lacks can undo.
var wrongPacket = regexp.MustCompile(` datagrams (between|to or from the media ports of) | SSRCs on | with (no payload|payload type )|` +
	`the SDP named | has c=| has port |the caller got |another INVITE transaction| is on no hop of the call|[1-9]\d* offers to |commands to other relays: | names \S+, want |From user is |: no SDP: |: no audio stream in the SDP`)

// shows reports whether the failed check c of ua-c's call shows a fault
// even if the calls' evidence cannot be used: in a packet that it saw, in
// Kamailio's log, or, if the run check passed, in a recording.
func (k Killed) shows(c runjson.SmokeCheck) bool {
	has := func(name string, ok bool) bool {
		return slices.ContainsFunc(k.Calls.Smoke, func(c runjson.SmokeCheck) bool { return c.Name == name && c.OK == ok })
	}
	switch {
	case named(c, "tone", "crosstalk"):
		return !has("run", false)
	case named(c, "kamailio log"):
		// Without the call's INVITE a line may be of the other call.
		return strings.Contains(c.Error, "kamailio logged ") && has("ua-c's call sip caller user", true)
	}
	return wrongPacket.MatchString(c.Error)
}

// OtherCall judges f01-other-call: ua-c's call through relay-b lost no
// packet either way and passed its smoke checks, and relay-b's block
// kept its state after the kill. A UA's failed checks of its own outputs
// void it, and a recording whose own check failed is not judged. Calls
// whose evidence cannot be used, or a bridge capture that is not whole, void
// it too, but what shows a fault still fails it.
func OtherCall(k Killed) g1.Observation {
	var fails, lost []string
	voids := lostEvidence(k.Calls)
	whole := len(voids) == 0
	unheard := func(c runjson.SmokeCheck) bool {
		ua, _, _ := strings.Cut(c.Name, " ")
		return named(c, "tone", "crosstalk") && slices.ContainsFunc(k.Calls.Smoke, func(r runjson.SmokeCheck) bool { return r.Name == ua+" recording" && !r.OK })
	}
	n := 0
	for _, d := range k.Calls.Directions {
		if d.From != "ua-c" && d.From != "ua-d" {
			continue
		}
		n++
		l := d.Loss.EndToEnd
		switch {
		case l.Unestimable != "" || l.Denominator == 0:
			voids = append(voids, fmt.Sprintf("%s to %s: no loss estimate (%q)", d.From, d.To, l.Unestimable))
		case l.Lost > 0:
			lost = append(lost, fmt.Sprintf("%s to %s lost %d of %d packets", d.From, d.To, l.Lost, l.Denominator))
		}
	}
	if n != 2 {
		voids = append(voids, fmt.Sprintf("ua-c's call has %d directions, not 2", n))
	}
	if why := lossUnknown(k.Calls); !whole || why != nil {
		lost, voids = nil, slices.Concat(voids, lost, why)
	}
	fails = append(fails, lost...)
	for _, c := range k.Calls.Smoke {
		own := strings.HasPrefix(c.Name, "ua-c ") || strings.HasPrefix(c.Name, "ua-d ") || strings.HasPrefix(c.Name, "ua-c's call ")
		switch {
		case !own || unheard(c):
		case unrecorded(c):
			voids = append(voids, smokeFailed(c))
		case !c.OK && !unusable(c) && (whole || k.shows(c)):
			fails = append(fails, smokeFailed(c))
		}
	}
	for _, e := range k.Record {
		var d struct{ Block, From, To string }
		if e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil && d.Block == k.BlockB && e.Realtime >= k.Marks["kill"].UnixNano() {
			fails = append(fails, fmt.Sprintf("relay-b's block %s went from %s to %s after the kill", d.Block, d.From, d.To))
		}
	}
	if k.Unread != nil {
		voids = append(voids, "the node's log was not read whole: "+k.Unread.Error())
	}
	return g1.NewObservation("f01-other-call", fails, voids)
}

// RelayEnd judges f01-relay-end: relay-a's Pod failed with its container
// ended by RTPengine's exit and never restarted, and no relay-a Pod of
// another UID followed.
func RelayEnd(k Killed) g1.Observation {
	var fails, voids []string
	var last *corev1.Pod
	for i, p := range k.Pods {
		switch {
		case p.Name != "relay-a":
		case last == nil || p.UID == last.UID:
			last = &k.Pods[i]
		default:
			fails = append(fails, fmt.Sprintf("relay-a of UID %s followed relay-a of UID %s", p.UID, last.UID))
		}
	}
	if !k.Whole || last == nil {
		voids = append(voids, "the watch of relay-a did not run throughout")
		return g1.NewObservation("f01-relay-end", fails, voids)
	}
	if last.Status.Phase != corev1.PodFailed {
		fails = append(fails, fmt.Sprintf("relay-a ended in phase %q, not Failed", last.Status.Phase))
	}
	for _, c := range last.Status.ContainerStatuses {
		t := c.State.Terminated
		switch {
		case c.Name != "relay":
		case c.RestartCount != 0:
			fails = append(fails, fmt.Sprintf("relay-a's container restarted %d times", c.RestartCount))
		case t == nil || t.ExitCode == 0 || !strings.Contains(t.Message, "rtpengine exited"):
			fails = append(fails, fmt.Sprintf("relay-a's container did not end with RTPengine's exit: %+v", c.State))
		}
	}
	return g1.NewObservation("f01-relay-end", fails, voids)
}

// endOf maps a block's state at its relay's end to relayEnded's next state and end reason.
var endOf = map[string][2]string{"Starting": {"Cleaning", "RelayEnded"}, "Serving": {"Quarantined", "UnplannedEnd"}}

// BlockEnd judges f01-block-end: relay-a's block left the state it had at
// the kill for the state endOf gives, its RelayEpoch ended with that
// reason, and a Serving block got a BlockQuarantine of that reason. It is
// void when the part of the log that was not read may have the move.
func BlockEnd(k Killed) g1.Observation {
	var fails, voids []string
	var state, from, to string
	for _, e := range k.Record {
		var d struct{ Block, From, To string }
		switch {
		case e.Kind != "block-state" || json.Unmarshal(e.Data, &d) != nil || d.Block != k.BlockA:
		case e.Realtime < k.Marks["kill"].UnixNano():
			state = d.To
		case to == "":
			from, to = d.From, d.To
		}
	}
	want, ok := endOf[state]
	switch {
	case k.Unread != nil && from != state:
		return g1.NewObservation("f01-block-end", nil, []string{fmt.Sprintf("the record does not show how relay-a's block %s left %q after the kill: %v", k.BlockA, state, k.Unread)})
	case !ok:
		voids = append(voids, fmt.Sprintf("relay-a's block %s was %q at the kill, not Starting or Serving", k.BlockA, state))
	case from != state || to != want[0]:
		fails = append(fails, fmt.Sprintf("relay-a's block %s went from %q to %q after the kill, want %s to %s", k.BlockA, from, to, state, want[0]))
	}
	if ok && k.EndReason != want[1] {
		fails = append(fails, fmt.Sprintf("relay-a's RelayEpoch ended with %q, want %s", k.EndReason, want[1]))
	}
	if state == "Serving" && !slices.ContainsFunc(k.Quarantines, func(q v1alpha1.BlockQuarantine) bool {
		return q.Spec.Block == k.BlockA && q.Spec.Reason == want[1]
	}) {
		fails = append(fails, fmt.Sprintf("no BlockQuarantine of %s for %s", k.BlockA, want[1]))
	}
	return g1.NewObservation("f01-block-end", fails, voids)
}

func (k Killed) judge() []g1.Observation {
	return []g1.Observation{F01Precondition(k), OneRTPengine(k), KillInCalls(k), MediaStopped(k), OtherCall(k), RelayEnd(k), BlockEnd(k)}
}

// F01 judges the run of test/e2e/g3/f01.sh in dir, or of f01lab.sh, which
// alone writes held.json.
func F01(dir string) ([]g1.Observation, error) {
	if _, err := os.Stat(filepath.Join(dir, "held.json")); err == nil {
		return f01Lab(dir)
	}
	k := Killed{Calls: callRun(filepath.Join(dir, "calls", "run.json"))}
	var a, b resourceapi.ResourceClaim
	var epochs v1alpha1.RelayEpochList
	var quarantines v1alpha1.BlockQuarantineList
	for name, v := range map[string]any{"claim-a.json": &a, "claim-b.json": &b,
		"relayepochs-after.json": &epochs, "blockquarantines.json": &quarantines} {
		if err := readJSON(filepath.Join(dir, name), v); err != nil {
			return nil, err
		}
	}
	for _, c := range []*resourceapi.ResourceClaim{&a, &b} {
		if c.Status.Allocation == nil || len(c.Status.Allocation.Devices.Results) != 1 {
			return nil, fmt.Errorf("claim %s has not one allocated device", c.Name)
		}
	}
	ra := a.Status.Allocation.Devices.Results[0]
	k.BlockA, k.BlockB = ra.Device, b.Status.Allocation.Devices.Results[0].Device
	var err error
	if k.UDPs, _, err = capture.ReadUDP(filepath.Join(dir, "calls", "capture", "bridge.pcap")); err != nil {
		return nil, err
	}
	if k.Marks, err = marks(filepath.Join(dir, "marks.tsv")); err != nil {
		return nil, err
	}
	ps, err := os.ReadFile(filepath.Join(dir, "processes-a.txt"))
	if err != nil {
		return nil, err
	}
	pids := map[string]bool{}
	for l := range strings.Lines(string(ps)) {
		if pid, ok := strings.CutPrefix(l, "rtpengine "); ok {
			pids[strings.TrimSpace(pid)] = true
		}
	}
	k.RTPengines = len(pids)
	// The pool of a block is its node.
	log, err := os.ReadFile(filepath.Join(dir, "summary", "node-"+ra.Pool+".log"))
	if err != nil {
		return nil, err
	}
	k.Record, k.Unread = g1.ReadEvents(bytes.NewReader(log))
	if k.Pods, err = g1.Watched[corev1.Pod](filepath.Join(dir, "pods-watch.json")); err != nil {
		return nil, err
	}
	_, err = os.Stat(filepath.Join(dir, "watch-whole"))
	k.Whole = err == nil
	if i := slices.IndexFunc(epochs.Items, func(e v1alpha1.RelayEpoch) bool { return e.Spec.ClaimUID == string(a.UID) }); i >= 0 {
		k.EndReason = epochs.Items[i].Status.Node.EndReason
	}
	k.Quarantines = quarantines.Items
	return k.judge(), nil
}
