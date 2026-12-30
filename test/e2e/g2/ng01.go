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
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	mediag2 "github.com/thc1006/dra-voip/test/media/g2"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// NG01 returns NG01's run of the call that r, a judged formal run of M01
// in call, made, with the path run in dir: r with case ID NG01, no
// variant, no G2 record, which belongs to r's run with its path
// judgments, and the judgments of ng01Checks, of kind ng-forward, with
// what mediag2.KeepGuards adds, the verdict mediag2.Derived gives, and the
// notes of those checks. A run that did not start or has no UAs keeps r's
// verdict.
func NG01(dir, call string, r runjson.Run) (runjson.Run, []string, error) {
	if r.CaseID != "M01" || r.Purpose != "formal" || r.Verdict == nil {
		return runjson.Run{}, nil, fmt.Errorf("run %s is not a judged formal run of M01", r.RunID)
	}
	m := r
	m.CaseID, m.Variant, m.Judgments, m.G2 = "NG01", "", nil, nil
	if len(r.NotStarted) > 0 || r.Uncalled() {
		return m, nil, nil
	}
	var eos v1alpha1.EndpointOwnershipList
	if err := ReadJSON(dir, "endpointownerships.json", &eos); err != nil {
		return m, nil, err
	}
	checks, read, notes := ng01Checks(call, r, eos.Items)
	var bridge []runjson.ID
	if slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.ID == "bridge-pcap" }) {
		bridge = []runjson.ID{"bridge-pcap"}
	}
	for _, c := range checks {
		j := runjson.Judgment{ID: runjson.ID(c.id), Kind: "ng-forward", Result: "holds", Evidence: read, EvidenceFrom: &r.Start, EvidenceTo: &r.End}
		if c.id != "ng01-no-dra-keys" {
			j.Evidence = slices.Concat(bridge, read)
		}
		// A key found fails the run, though another node's capture voids.
		switch {
		case c.err != nil:
			j.Result, j.Reasons = "fail", []runjson.Reason{reason("content/"+c.id, c.err)}
		case c.void != nil:
			j.Result, j.Reasons = "void", []runjson.Reason{reason("observation-requirement/"+c.id, errors.New(g0a.MaskText(call, c.void.Error())))}
		}
		m.Judgments = append(m.Judgments, j)
	}
	mediag2.KeepGuards(&m, r)
	m.Verdict = mediag2.Derived(m, r.Verdict, "NG01 judgment")
	return m, notes, nil
}

// ng01Commands are the commands of M01's call that NG01 follows from
// Kamailio through the gate to RTPengine.
var ng01Commands = []string{"offer", "answer", "delete"}

// ngCheck is the outcome of one NG01 judgment: it fails with err, or
// voids with void.
type ngCheck struct {
	id        string
	err, void error
}

// KamailioRequests returns the NG requests for call callID that Kamailio,
// at kamailio, sent to the gate at gate in udps, as GateRequests does.
func KamailioRequests(udps []capture.UDP, kamailio netip.Addr, gate netip.AddrPort, callID string) ([]ngstream.Message, error) {
	reqs, err := GateRequests(udps, kamailio, gate)
	return slices.DeleteFunc(reqs, func(m ngstream.Message) bool { return m.Value["call-id"] != callID }), err
}

// GateRequests returns the NG requests that Kamailio, at kamailio, sent
// to the gate at gate in udps, once each: Kamailio sends a request again
// under the same cookie.
func GateRequests(udps []capture.UDP, kamailio netip.Addr, gate netip.AddrPort) ([]ngstream.Message, error) {
	var reqs []ngstream.Message
	for _, u := range udps {
		if u.Src.Addr() != kamailio || u.Dst != gate {
			continue
		}
		cookie, rest, _ := bytes.Cut(u.Payload, []byte(" "))
		v, next, err := offline.DecodeBencode(rest, 0)
		d, ok := v.(map[string]any)
		if err != nil || !ok || next != len(rest) {
			return nil, fmt.Errorf("the datagram from %v to %v at %s is not an NG request", u.Src, u.Dst, u.At.Format("15:04:05.000"))
		}
		if !slices.ContainsFunc(reqs, func(m ngstream.Message) bool { return m.Cookie == string(cookie) }) {
			reqs = append(reqs, ngstream.Message{At: u.At, Cookie: string(cookie), Value: d})
		}
	}
	return reqs, nil
}

// forwarded judges ng01-offer, ng01-answer and ng01-delete: each request
// of reqs, Kamailio's for the call, must be in exactly one message of
// sent, what the gate sent RTPengine, without its dra-* keys and
// otherwise equal. A command Kamailio did not send voids its judgment, and
// so does missed, why sent may lack a message; one sent twice still fails.
// The notes list the messages of sent that are no request of reqs.
func forwarded(reqs, sent []ngstream.Message, missed error) (checks []ngCheck, notes []string) {
	matched := make([]bool, len(sent))
	for _, cmd := range ng01Commands {
		c := ngCheck{id: "ng01-" + cmd}
		var errs []error
		for _, r := range reqs {
			if r.Value["command"] != cmd {
				continue
			}
			copies := Forwards(r, sent)
			for _, i := range copies {
				matched[i] = true
			}
			if missed != nil {
				// TCP may have sent one message again, under its cookie.
				copies = slices.CompactFunc(copies, func(i, j int) bool { return sent[i].Cookie == sent[j].Cookie })
			}
			if len(copies) > 1 || len(copies) == 0 && missed == nil {
				errs = append(errs, fmt.Errorf("the %s from Kamailio under cookie %s reached RTPengine %d times, want once", cmd, r.Cookie, len(copies)))
			}
		}
		c.err, c.void = errors.Join(errs...), missed
		if !slices.ContainsFunc(reqs, func(r ngstream.Message) bool { return r.Value["command"] == cmd }) {
			c.void = fmt.Errorf("no %s from Kamailio for the call", cmd)
		}
		checks = append(checks, c)
	}
	for i, m := range sent {
		if !matched[i] {
			notes = append(notes, fmt.Sprintf("%s %v under cookie %s, not Kamailio's", m.At.Format("15:04:05.000"), m.Value["command"], m.Cookie))
		}
	}
	return checks, notes
}

// Forwards returns the indexes of the messages of sent, what a gate sent
// RTPengine, that are Kamailio's request r without its dra-* keys.
func Forwards(r ngstream.Message, sent []ngstream.Message) []int {
	want := map[string]any{}
	for k, v := range r.Value {
		if !strings.HasPrefix(k, "dra-") {
			want[k] = v
		}
	}
	var copies []int
	for i, m := range sent {
		if reflect.DeepEqual(m.Value, want) {
			copies = append(copies, i)
		}
	}
	return copies
}

// draKeys returns an error naming each message of dirs that has a dra-*
// key, which the gate must never send on or get back.
func draKeys(dirs []ngstream.Direction) error {
	var errs []error
	for _, d := range dirs {
		for _, m := range d.Messages {
			for _, k := range slices.Sorted(maps.Keys(m.Value)) {
				if strings.HasPrefix(k, "dra-") {
					errs = append(errs, fmt.Errorf("%v to %v under cookie %s has %s", d.Src, d.Dst, m.Cookie, k))
				}
			}
		}
	}
	return errors.Join(errs...)
}

// backend is a capture of the connections from a gate to RTPengine on one
// node's loopback, split into NG messages, and why it may lack some.
type backend struct {
	id   runjson.ID
	dirs []ngstream.Direction
	err  error
}

// allCaptured returns an error unless tcpdump, which printed stderr, lost
// no packet and captured as many frames as file holds. The capture is on
// lo, where tcpdump's filter gets each packet twice.
func allCaptured(file, stderr string) error {
	captured, err := g0a.TcpdumpLoopbackStats(stderr)
	if err != nil {
		return err
	}
	_, st, err := capture.ReadUDP(file)
	if err == nil && st.Frames != captured {
		err = fmt.Errorf("tcpdump captured %d frames, the file holds %d", captured, st.Frames)
	}
	return err
}

// backendQuiet is Go's keepalive of 15 s, which the gate's connection to
// RTPengine has, and 1 s for the kernel's timer.
const backendQuiet = 16 * time.Second

// quietPast reports whether cp, a capture of segs on lo without a packet
// after the BYE, has all there was: it ran past the BYE, tcpdump left no
// packet it received unread, and the connection was open to the end.
func quietPast(cp runjson.Capture, s runjson.StopHealth, segs []capture.TCP) bool {
	_, err := g0a.TcpdumpStats(string(cp.Stderr), nil)
	closed := slices.ContainsFunc(segs, func(t capture.TCP) bool { return t.FIN || t.RST })
	return err == nil && !closed && runjson.RanPast(cp, s) &&
		cp.LastPacketAt != nil && !cp.LastPacketAt.Before(cp.Stop.At.Add(-backendQuiet))
}

// backends returns the backend captures of r, the formal run in call, by
// node: the captures whose health expects ng-backend.
func backends(call string, r runjson.Run) map[string]backend {
	out := map[string]backend{}
	for _, cp := range r.Captures {
		i := slices.IndexFunc(r.CaptureHealth, func(h runjson.CaptureHealth) bool { return h.Capture == cp.ID })
		if i < 0 || r.CaptureHealth[i].Expect != "ng-backend" {
			continue
		}
		b, h := backend{id: cp.ID}, r.CaptureHealth[i]
		quiet := false
		j := slices.IndexFunc(r.Files, func(f runjson.File) bool { return f.ID == cp.PCAP })
		if j < 0 {
			b.err = fmt.Errorf("capture %s has no pcap file", cp.ID)
		} else {
			file := filepath.Join(call, string(r.Files[j].Path))
			segs, cut, err := capture.ReadTCP(file)
			quiet = quietPast(cp, h.Stop, segs)
			if err == nil && cut {
				err = errors.New("the file is cut inside a record")
			}
			var serr error
			b.dirs, serr = ngstream.Split(segs, ngstream.GateCookie)
			err = cmp.Or(err, serr, allCaptured(file, string(cp.Stderr)))
			if i := slices.IndexFunc(b.dirs, func(d ngstream.Direction) bool { return d.Cut > 0 }); err == nil && i >= 0 {
				err = fmt.Errorf("%d bytes from %v to %v are of no NG message", b.dirs[i].Cut, b.dirs[i].Src, b.dirs[i].Dst)
			}
			if err != nil {
				b.err = fmt.Errorf("capture %s: %s", cp.ID, g0a.MaskText(call, err.Error()))
			}
		}
		if !h.Ready.OK || !h.Stop.OK && !quiet || !h.Drops.OK {
			b.err = fmt.Errorf("capture %s is not whole", cp.ID)
		}
		out[string(cp.Host)] = b
	}
	return out
}

// ng01Checks judges NG01 on r, the formal run in call, with eos, the
// EndpointOwnerships of its path run. ng01-no-dra-keys judges draKeys on
// each node that has a relay's block and is void when a relay has none, the
// others forwarded on the gate of the relay that took the call's first
// offer. Those are void unless the bridge capture and that gate's capture
// are whole, but one that failed still fails. It returns the backend
// captures it read and the notes of forwarded.
func ng01Checks(call string, r runjson.Run, eos []v1alpha1.EndpointOwnership) (checks []ngCheck, read []runjson.ID, notes []string) {
	bs := backends(call, r)
	t, relay, offer, unknown := chosenOffer(call)
	pick := fmt.Sprintf("%s:%d", relay.IP, relay.NGPort)
	var dirs []ngstream.Direction
	var sent []ngstream.Message
	var voids []error
	var missed error // why sent may lack a message
	nodes, gates := map[string]bool{}, map[string]bool{}
	for _, eo := range eos {
		for _, b := range eo.Spec.Blocks {
			gate := fmt.Sprintf("%s:%d", b.GateIngress.BindIP, b.GateIngress.Port)
			if !slices.ContainsFunc(t.Relays, func(rl topology.Relay) bool { return gate == fmt.Sprintf("%s:%d", rl.IP, rl.NGPort) }) {
				continue
			}
			gates[gate] = true
			var node string
			if o := eo.Spec.Owners; len(o) > 0 {
				node = o[len(o)-1].NodeName
			}
			c, ok := bs[node]
			if !ok {
				c.err = fmt.Errorf("no capture of the connections to RTPengine on node %q", node)
			}
			if (c.err == nil || len(c.dirs) > 0) && !nodes[node] {
				dirs, read = append(dirs, c.dirs...), append(read, c.id)
			}
			nodes[node] = true
			if c.err != nil {
				voids = append(voids, c.err)
			}
			if gate == pick && unknown == nil {
				missed = cmp.Or(missed, c.err)
				for _, d := range c.dirs {
					if d.Dst.Port() == uint16(b.RelayBackend.Port) {
						sent = append(sent, d.Messages...)
					}
				}
			}
		}
	}
	for _, rl := range t.Relays {
		gate := fmt.Sprintf("%s:%d", rl.IP, rl.NGPort)
		if gates[gate] {
			continue
		}
		err := fmt.Errorf("no EndpointOwnership has the gate %s", gate)
		voids = append(voids, err)
		if gate == pick && unknown == nil {
			missed = err
		}
	}
	var reqs []ngstream.Message
	var st capture.Stats
	if unknown == nil {
		var udps []capture.UDP
		udps, st, unknown = capture.ReadUDP(filepath.Join(call, "capture", "bridge.pcap"))
		if unknown == nil {
			reqs, unknown = KamailioRequests(udps, t.Kamailio.IP, netip.MustParseAddrPort(pick), offer["call-id"])
		}
	}
	if unknown == nil {
		checks, notes = forwarded(reqs, sent, missed)
		// The gate may have dropped a request that the capture lacks.
		lost := bridgeWhole(r, st.Frames)
		if err := st.Lost(); err != nil {
			lost = fmt.Errorf("the bridge capture %w", err)
		}
		for i := range checks {
			checks[i].void = cmp.Or(checks[i].void, lost)
		}
	} else {
		for _, cmd := range ng01Commands {
			checks = append(checks, ngCheck{id: "ng01-" + cmd, void: unknown})
		}
	}
	keys := ngCheck{id: "ng01-no-dra-keys", err: draKeys(dirs), void: errors.Join(voids...)}
	if len(nodes) == 0 {
		keys.void = errors.New("no node has a relay's block")
	}
	return append(checks, keys), read, notes
}
