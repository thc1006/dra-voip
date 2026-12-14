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
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Killed is what F01's run saw: the calls of ua-a through relay-1, which
// is relay-a, and of ua-c through relay-2, which is relay-b, with their
// capture; the marks before and after the kill of relay-a's RTPengine;
// the RTPengine PIDs found in relay-a; the event record of their node;
// and the block of relay-b.
type Killed struct {
	Calls      runjson.Run
	UDPs       []capture.UDP
	Marks      map[string]time.Time
	RTPengines int
	Record     []events.Event
	BlockB     string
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
	return observation("f01-precondition", nil, voids)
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
	return observation("f01-media-stopped", fails, nil)
}

// OtherCall judges f01-other-call: ua-c's call through relay-b lost no
// packet either way and passed its smoke checks, and relay-b's block
// kept its state after the kill.
func OtherCall(k Killed) g1.Observation {
	var fails, voids []string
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
			fails = append(fails, fmt.Sprintf("%s to %s lost %d of %d packets", d.From, d.To, l.Lost, l.Denominator))
		}
	}
	if n != 2 {
		voids = append(voids, fmt.Sprintf("ua-c's call has %d directions, not 2", n))
	}
	for _, c := range k.Calls.Smoke {
		own := strings.HasPrefix(c.Name, "ua-c ") || strings.HasPrefix(c.Name, "ua-d ") || strings.HasPrefix(c.Name, "ua-c's call ")
		// Kamailio's log check reads the log of both calls.
		if !c.OK && !unusable(c) && own && c.Name != "ua-c's call kamailio log" {
			fails = append(fails, smokeFailed(c))
		}
	}
	for _, e := range k.Record {
		var d struct{ Block, From, To string }
		if e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil && d.Block == k.BlockB && e.Realtime >= k.Marks["kill"].UnixNano() {
			fails = append(fails, fmt.Sprintf("relay-b's block %s went from %s to %s after the kill", d.Block, d.From, d.To))
		}
	}
	return observation("f01-other-call", fails, voids)
}
