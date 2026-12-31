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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// f01Held are the calls through relay-a and f01Other is the one through
// relay-b, by their directories in the run's.
var f01Held = []string{"held/calls/held-1", "held/calls/held-2"}

const f01Other = "other/calls/call"

// labKilled is what F01's run on the lab saw: Killed, whose kill mark is
// by worker-a's clock, and the host's times around the kill and of the
// callers' hanging up; the relays; and each held call.
type labKilled struct {
	Killed
	kill, killed, hangup time.Time
	relays               []topology.Relay // relay-a and relay-b
	alive                bool             // the kill hit a running RTPengine
	held                 []labHeld
	claimA               string                // the UID of relay-a's claim
	lostA, lostB         string                // why the node's log may lack an event, or ""
	tried                map[relayed]time.Time // by readTried
	unread               map[string]error      // files by name
}

// labHeld is one of the calls through relay-a: where its UAs take media,
// and its caller's steps.
type labHeld struct {
	name  string
	at    [2]netip.AddrPort
	steps []labStep
}

// relayed is an RTP packet that a relay sent on to a UA.
type relayed struct {
	from, to netip.AddrPort
	ssrc, ts uint32
	seq      uint16
	pt       uint8
	sum      string // the payload's SHA-256, in hex
}

// labStep is a line of steps.jsonl.
type labStep struct {
	ID, Result, CallID string
	Start, End         time.Time
}

// lost returns why files could not be read.
func (k labKilled) lost(files ...string) (whys []string) {
	for _, f := range files {
		if err := k.unread[f]; err != nil {
			whys = append(whys, f+": "+err.Error())
		}
	}
	return whys
}

// media returns when relay's media to addr came first and last, zero for
// none.
func (k labKilled) media(relay int, addr netip.AddrPort) (first, last time.Time) {
	for _, u := range k.UDPs {
		if u.Dst == addr && relay < len(k.relays) && fromMedia(u, k.relays[relay]) {
			if first.IsZero() {
				first = u.At
			}
			last = u.At
		}
	}
	return first, last
}

// fromMedia reports whether r's media ports sent u.
func fromMedia(u capture.UDP, r topology.Relay) bool {
	return u.Src.Addr() == r.IP && u.Src.Port() >= r.MediaMin && u.Src.Port() <= r.MediaMax
}

// precondition judges f01-precondition: the kill hit a running RTPengine. A
// kill.json that was not read is for f01-kill, as this row alone would decide
// the run.
func (k labKilled) precondition() g1.Observation {
	var voids []string
	if k.unread["kill.json"] == nil && !k.alive {
		voids = append(voids, "the kill found no RTPengine running")
	}
	return g1.NewObservation("f01-precondition", nil, voids)
}

// inCalls judges f01-kill: relay-a sent media to both sides of both held
// calls up to the kill.
func (k labKilled) inCalls() g1.Observation {
	voids := k.lost("marks.tsv", "kill.json", "topology.json", "capture/bridge.pcap")
	for _, c := range k.held {
		for _, addr := range c.at {
			if first, last := k.media(0, addr); first.IsZero() || !first.Before(k.kill) || last.Before(k.kill.Add(-stopWait)) {
				voids = append(voids, fmt.Sprintf("%s: relay-a sent no media to %s up to the kill", c.name, addr))
			}
		}
		voids = append(voids, k.lost(c.name)...)
	}
	return g1.NewObservation("f01-kill", nil, voids)
}

// oneRTPengine judges f01-one-rtpengine: relay-a had one before the kill.
func (k labKilled) oneRTPengine() g1.Observation {
	var fails []string
	voids := k.lost("procs-before.txt")
	switch {
	case k.RTPengines > 1:
		fails = append(fails, fmt.Sprintf("relay-a had %d RTPengine processes, not 1", k.RTPengines))
	case k.RTPengines == 0:
		voids = append(voids, "procs-before.txt has no RTPengine of relay-a")
	}
	return g1.NewObservation("f01-one-rtpengine", fails, voids)
}

// mediaStopped judges f01-media-stopped: relay-a sent no media later than
// stopWait after the kill returned.
func (k labKilled) mediaStopped() g1.Observation {
	const kind = "f01-media-stopped"
	voids := k.lost("marks.tsv", "topology.json", "capture/bridge.pcap")
	if len(voids) > 0 || k.killed.IsZero() {
		return g1.NewObservation(kind, nil, append(voids, "no media of relay-a after the kill can be told"))
	}
	var fails []string
	if i := slices.IndexFunc(k.UDPs, func(u capture.UDP) bool { return u.At.After(k.killed.Add(stopWait)) && fromMedia(u, k.relays[0]) }); i >= 0 {
		fails = append(fails, fmt.Sprintf("relay-a sent media to %s at %s, after the kill ended at %s", k.UDPs[i].Dst, k.UDPs[i].At, k.killed))
	}
	return g1.NewObservation(kind, fails, k.lost("capture"))
}

// earlier returns a check of whether a packet of r's capture is one that a
// relay sent on in a run of ua-c's calls that the driver gave up, before that
// run ended. If such a run was not read, the check takes any packet from a
// relay's media ports to r's UAs before r's INVITE for one.
func (k labKilled) earlier(r sip.Run) func(capture.UDP) bool {
	var invite time.Time
	if i := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool {
		m, err := sipmsg.Parse(u.Payload)
		return err == nil && m.IsRequest && m.Method == "INVITE"
	}); i >= 0 {
		invite = r.Bridge[i].At
	}
	a, _ := r.Topology.UA(r.A.Name)
	b, _ := r.Topology.UA(r.B.Name)
	return func(u capture.UDP) bool {
		if !slices.ContainsFunc(k.relays, func(r topology.Relay) bool { return fromMedia(u, r) }) {
			return false
		}
		if to := u.Dst.Addr(); k.unread[triedRuns] != nil && (to == a.IP || to == b.IP) && u.At.Before(invite) {
			return true
		}
		h, payload, err := rtp.Parse(u.Payload)
		return err == nil && u.At.Before(k.tried[relayed{u.Src, u.Dst, h.SSRC, h.Timestamp, h.Seq, h.PayloadType, fmt.Sprintf("%x", sha256.Sum256(payload))}])
	}
}

// otherCall judges f01-other-call: the call r through relay-b passes the
// oracle until its caller hung up, and relay-b's block kept its state. The
// media of the runs given up before r's is not from outside r.
func (k labKilled) otherCall(r sip.Run) g1.Observation {
	voids := k.lost("marks.tsv", "claim-b.json", "node-worker-b.log", triedRuns)
	r.Bridge = slices.DeleteFunc(slices.Clone(r.Bridge), k.earlier(r))
	var fails []string
	if !k.hangup.IsZero() {
		f, v, _ := sip.Steady(r, k.hangup)
		fails, voids = append(fails, f...), append(voids, v...)
	}
	at := "" // the block's state at the kill
	for _, m := range k.moves(k.BlockB) {
		if k.kill.IsZero() || m.at.Before(k.kill) {
			at = m.to
		} else {
			fails = append(fails, fmt.Sprintf("relay-b's block %s went from %s to %s after the kill", k.BlockB, m.from, m.to))
		}
	}
	if k.lostB != "" {
		voids = append(voids, "node-worker-b.log: "+k.lostB)
	}
	if at != "Serving" {
		voids = append(voids, fmt.Sprintf("node-worker-b.log has relay-b's block %s in state %q at the kill, not Serving", k.BlockB, at))
	}
	return g1.NewObservation("f01-other-call", fails, voids)
}

// blockMove is a block's change of state by its node's clock.
type blockMove struct {
	at       time.Time
	from, to string
}

// moves returns the moves of block.
func (k labKilled) moves(block string) (ms []blockMove) {
	for _, e := range k.Record {
		var d struct{ Block, From, To string }
		if e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil && d.Block == block {
			ms = append(ms, blockMove{time.Unix(0, e.Realtime), d.From, d.To})
		}
	}
	return ms
}

// movedOn reports whether relay-a's block has a move after the kill from
// the state it had at the kill.
func (k labKilled) movedOn() bool {
	ms := k.moves(k.BlockA)
	i := slices.IndexFunc(ms, func(m blockMove) bool { return !m.at.Before(k.Marks["kill"]) })
	return i > 0 && ms[i].from == ms[i-1].to
}

// blockEnd is BlockEnd. A file that was not read leaves out only what it
// would show.
func (k labKilled) blockEnd() g1.Observation {
	voids := k.lost("kill.json", "claim-a.json", "node-worker-a.log", "relayepochs.json", "blockquarantines.json")
	if k.lostA != "" {
		voids = append(voids, "node-worker-a.log: "+k.lostA)
	}
	whole := k.lostA == "" && k.unread["node-worker-a.log"] == nil
	if k.lost("kill.json", "claim-a.json") != nil || !whole && !k.movedOn() {
		return g1.NewObservation("f01-block-end", nil, voids)
	}
	if k.unread["relayepochs.json"] != nil {
		k.EndReason = endOf["Serving"][1]
	}
	if k.unread["blockquarantines.json"] != nil {
		k.Quarantines = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: k.BlockA, Reason: endOf["Serving"][1]}}}
	}
	o := BlockEnd(k.Killed)
	if len(voids) > 0 && o.Result != "fail" {
		return g1.NewObservation(o.Kind, nil, voids)
	}
	return o
}

// readF01Lab reads the run of test/e2e/g3/f01lab.sh in dir.
func readF01Lab(dir string) labKilled {
	k := labKilled{unread: map[string]error{}}
	read := func(name string, f func(file string) error) {
		if err := f(filepath.Join(dir, name)); err != nil {
			k.unread[name] = err
		}
	}
	into := func(v any) func(string) error { return func(file string) error { return readJSON(file, v) } }
	read("marks.tsv", func(file string) (err error) {
		k.Marks, err = marks(file)
		k.kill, k.killed, k.hangup = k.Marks["kill"], k.Marks["killed"], k.Marks["hangup"]
		k.tried, k.unread[triedRuns] = readTried(dir, k.Marks)
		if err == nil && (k.kill.IsZero() || k.killed.IsZero() || k.hangup.IsZero()) {
			err = errors.New("a mark is missing")
		}
		return err
	})
	var kill struct {
		Alive bool
		At    int64
	}
	read("kill.json", into(&kill))
	k.alive = kill.Alive
	if !k.alive && k.unread["kill.json"] == nil {
		k.killed = time.Time{} // what followed is not the kill's doing
	}
	k.Marks = map[string]time.Time{"kill": time.Unix(0, kill.At), "killed": k.killed}
	read("procs-before.txt", func(file string) error {
		b, err := os.ReadFile(file)
		k.RTPengines = strings.Count(string(b), " rtpengine\n")
		if strings.Contains(string(b), " rtpengine?") {
			return errors.New("procs-before.txt has an rtpengine without its argv")
		}
		return err
	})
	var top topology.Topology
	read("topology.json", into(&top))
	if k.relays = top.Relays; len(k.relays) != 2 && k.unread["topology.json"] == nil {
		k.unread["topology.json"] = fmt.Errorf("%d relays, not 2", len(k.relays))
	}
	read("capture/bridge.pcap", func(file string) (err error) {
		var st capture.Stats
		k.UDPs, st, err = capture.ReadUDP(file)
		if _, why := g2.CaptureHoles(dir, "bridge", st); len(why) > 0 {
			k.unread["capture"] = errors.New(strings.Join(why, "; "))
		}
		return err
	})
	read("claim-a.json", func(file string) error {
		uid, a, err := allocatedBlock(file)
		k.claimA, k.BlockA = uid, a.Device
		return err
	})
	read("claim-b.json", func(file string) error {
		_, b, err := allocatedBlock(file)
		k.BlockB = b.Device
		return err
	})
	for _, name := range []string{"node-worker-a.log", "node-worker-b.log"} {
		read(name, func(file string) error {
			b, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			es, err := g1.ReadEvents(bytes.NewReader(b))
			k.Record = append(k.Record, es...)
			_, lost := g1.Whole(es)
			if cut := g1.LogCut(b); lost == "" && cut != nil {
				lost = cut.Error()
			}
			if name == "node-worker-a.log" {
				k.lostA = lost
			} else {
				k.lostB = lost
			}
			return err
		})
	}
	var epochs v1alpha1.RelayEpochList
	read("relayepochs.json", into(&epochs))
	if i := slices.IndexFunc(epochs.Items, func(e v1alpha1.RelayEpoch) bool { return e.Spec.ClaimUID == k.claimA }); i >= 0 {
		k.EndReason = epochs.Items[i].Status.Node.EndReason
	}
	var quarantines v1alpha1.BlockQuarantineList
	read("blockquarantines.json", func(file string) error { return readList(file, &quarantines) })
	k.Quarantines = quarantines.Items
	read("pods-watch.json", func(file string) error {
		ps, err := seen[corev1.Pod](file)
		for _, p := range ps {
			if p.Object.Namespace == "voip-ns1" {
				k.Pods = append(k.Pods, p.Object)
			}
		}
		_, werr := os.Stat(filepath.Join(dir, "watch-whole"))
		k.Whole = err == nil && werr == nil
		return err
	})
	for _, name := range f01Held {
		c := labHeld{name: name}
		read(name, func(call string) (err error) {
			c.steps, err = labSteps(filepath.Join(call, "ua-a"))
			for i, ua := range []string{"ua-a", "ua-b"} {
				in, ierr := sip.ReadPackets(filepath.Join(call, ua, "out", "rtp-in.tsv"))
				if len(in) > 0 {
					c.at[i] = in[0].To
				}
				err = errors.Join(err, ierr)
			}
			return err
		})
		k.held = append(k.held, c)
	}
	return k
}

// triedRuns names the files of readTried in labKilled.unread.
const triedRuns = "other-N"

// readTried reads the runs of ua-c's calls that the driver gave up as relay-b
// had no media of their first call: other-1, other-2 and so on, by the
// directories in dir and the marks in ends. It returns the packets that ua-c
// and ua-d sent each other in those calls, as the relay that they sent to
// sends them on, with the end of the run.
func readTried(dir string, ends map[string]time.Time) (map[relayed]time.Time, error) {
	tried := map[relayed]time.Time{}
	entries, err := os.ReadDir(dir)
	errs := []error{err}
	names := slices.Collect(maps.Keys(ends))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	last := 0
	for _, name := range names {
		if s, ok := strings.CutPrefix(name, "other-"); ok {
			n, _ := strconv.Atoi(s)
			last = max(last, n)
		}
	}
	for n := 1; n <= last; n++ {
		run := fmt.Sprintf("other-%d", n)
		if ends[run].IsZero() {
			errs = append(errs, fmt.Errorf("no mark of the end of %s", run))
		}
		var out [2][]sip.Packet
		for i, ua := range []string{"ua-c", "ua-d"} {
			files := filepath.Join(run, "calls", "call", ua, "out")
			log := filepath.Join(files, "rtp-out.tsv")
			ps, err := sip.ReadPackets(filepath.Join(dir, log))
			if err == nil && len(ps) == 0 {
				err = fmt.Errorf("%s is empty", log)
			}
			out[i], errs = ps, append(errs, err, wholeLogs(filepath.Join(dir, files)))
		}
		for i, sent := range out {
			if peer := out[1-i]; len(peer) > 0 {
				for _, p := range sent {
					tried[relayed{peer[0].To, peer[0].From, p.SSRC, p.TS, p.Seq, p.PT, p.Sum}] = ends[run]
				}
			}
		}
	}
	return tried, errors.Join(errs...)
}

// allocatedBlock returns the UID of the claim in file and its block, whose
// pool is its node.
func allocatedBlock(file string) (uid string, block resourceapi.DeviceRequestAllocationResult, err error) {
	var c resourceapi.ResourceClaim
	if err := readJSON(file, &c); err != nil {
		return "", block, err
	}
	if c.Status.Allocation == nil || len(c.Status.Allocation.Devices.Results) != 1 {
		return "", block, errors.New("not one allocated device")
	}
	return string(c.UID), c.Status.Allocation.Devices.Results[0], nil
}

// labSteps reads the steps that the UA of directory dir ran in a call.
func labSteps(dir string) (steps []labStep, err error) {
	b, err := os.ReadFile(filepath.Join(dir, "out", "steps.jsonl"))
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(b)) {
		var s labStep
		if err := json.Unmarshal([]byte(line), &s); err != nil {
			return steps, fmt.Errorf("steps.jsonl: %w", err)
		}
		steps = append(steps, s)
	}
	return steps, nil
}

// f01Lab judges the run of test/e2e/g3/f01lab.sh in dir.
func f01Lab(dir string) ([]g1.Observation, error) {
	k := readF01Lab(dir)
	other, err := sip.ReadCall(dir, f01Other, "ua-c", "ua-d", oracleG0b, "g0b")
	if err != nil {
		return nil, err
	}
	obs := []g1.Observation{k.precondition(), k.inCalls(), k.oneRTPengine(), k.mediaStopped(), k.otherCall(other), RelayEnd(k.Killed), k.blockEnd(), k.record(dir)}
	obs[0] = besideFail(obs[0], "f01-killed", obs[1:])
	return obs, nil
}
