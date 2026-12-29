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

// F01Precondition judges f01-precondition: relay-a had one RTPengine,
// killed after both relays answered and before either deleted a call,
// while relay-a sent media to both sides, and the calls' evidence can be
// used.
func F01Precondition(k Killed) g1.Observation {
	var voids []string
	kill, killed := k.Marks["kill"], k.Marks["killed"]
	if kill.IsZero() || killed.IsZero() {
		voids = append(voids, "no kill and killed marks")
	}
	if k.RTPengines != 1 {
		voids = append(voids, fmt.Sprintf("relay-a had %d RTPengine processes, not 1", k.RTPengines))
	}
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
	for _, ua := range []string{"ua-a", "ua-b"} {
		if _, ok := k.lastFromRelay(ua, kill); !ok {
			voids = append(voids, "relay-a sent no RTP to "+ua+" before the kill")
		}
	}
	if len(k.Calls.Smoke) == 0 {
		voids = append(voids, "run.json has no smoke check")
	}
	for _, c := range k.Calls.Smoke {
		if unusable(c) {
			voids = append(voids, smokeFailed(c))
		}
	}
	return g1.NewObservation("f01-precondition", nil, voids)
}

// MediaStopped judges f01-media-stopped: relay-a sent no RTP to either
// side later than stopWait after the kill returned.
func MediaStopped(k Killed) g1.Observation {
	var fails []string
	for _, ua := range []string{"ua-a", "ua-b"} {
		if last, _ := k.lastFromRelay(ua, k.Marks["kill"]); last.After(k.Marks["killed"].Add(stopWait)) {
			fails = append(fails, fmt.Sprintf("relay-a sent RTP to %s at %s, after the kill ended at %s", ua, last, k.Marks["killed"]))
		}
	}
	return g1.NewObservation("f01-media-stopped", fails, nil)
}

// OtherCall judges f01-other-call: ua-c's call through relay-b lost no
// packet either way and passed its smoke checks, and relay-b's block
// kept its state after the kill. A bridge capture that is not whole leaves
// the loss void.
func OtherCall(k Killed) g1.Observation {
	var fails, lost, voids []string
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
	if why := lossUnknown(k.Calls); why != nil {
		lost, voids = nil, slices.Concat(voids, lost, why)
	}
	fails = append(fails, lost...)
	for _, c := range k.Calls.Smoke {
		own := strings.HasPrefix(c.Name, "ua-c ") || strings.HasPrefix(c.Name, "ua-d ") || strings.HasPrefix(c.Name, "ua-c's call ")
		switch {
		case !own:
		case unrecorded(c):
			voids = append(voids, smokeFailed(c))
		case !c.OK && !unusable(c):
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

// F01 judges the run of test/e2e/g3/f01.sh in dir, or of f01lab.sh, which
// alone writes held.json.
func F01(dir string) ([]g1.Observation, error) {
	if _, err := os.Stat(filepath.Join(dir, "held.json")); err == nil {
		return f01Lab(dir)
	}
	var k Killed
	var a, b resourceapi.ResourceClaim
	var epochs v1alpha1.RelayEpochList
	var quarantines v1alpha1.BlockQuarantineList
	for name, v := range map[string]any{"calls/run.json": &k.Calls, "claim-a.json": &a, "claim-b.json": &b,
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
	for l := range strings.Lines(string(ps)) {
		if strings.HasPrefix(l, "rtpengine ") {
			k.RTPengines++
		}
	}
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
	return []g1.Observation{F01Precondition(k), MediaStopped(k), OtherCall(k), RelayEnd(k), BlockEnd(k)}, nil
}
