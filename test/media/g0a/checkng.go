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

package g0a

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// kamailioLogCheck is the one CheckNG check that does not read the capture.
const kamailioLogCheck = "kamailio log"

// ngCommands are the NG commands of a call, as bencode within the request.
var ngCommands = []string{"offer", "answer", "delete"}

func ngCommand(payload []byte) string {
	for _, c := range ngCommands {
		if bytes.Contains(payload, fmt.Appendf(nil, "7:command%d:%s", len(c), c)) {
			return c
		}
	}
	return ""
}

// ngCookie splits an NG message into its cookie and the rest.
func ngCookie(payload []byte) (string, []byte) {
	c, rest, _ := bytes.Cut(payload, []byte(" "))
	return string(c), rest
}

// CheckNG checks the NG traffic in a capture of the single call c, with no
// Call-ID matching: the caller's relay must get one offer cookie (a
// retransmission reuses it) and at least one answer and delete, each delete
// answered ok; other relays no call command, pings aside; and Kamailio's
// log G0-READY and no G0-FAIL.
func CheckNG(udps []capture.UDP, t topology.Topology, c Call, kamailioLog []byte) []Check {
	names := []string{"ng offer", "ng answer", "ng delete", "ng other relays", kamailioLogCheck}
	relay, err := t.Relay(t.Sets[c.Caller])
	if err != nil {
		var checks []Check
		for _, n := range names {
			checks = append(checks, Check{Name: n, Err: err})
		}
		return checks
	}
	ngAddr := netip.AddrPortFrom(relay.IP, relay.NGPort)
	cookies := map[string][]string{}
	replies := map[string][]byte{}
	var others []string
	for _, u := range udps {
		if u.Src == ngAddr {
			cookie, rest := ngCookie(u.Payload)
			replies[cookie] = rest
			continue
		}
		cmd := ngCommand(u.Payload)
		if cmd == "" || u.Src.Addr() != t.Kamailio.IP {
			continue
		}
		cookie, _ := ngCookie(u.Payload)
		switch {
		case u.Dst == ngAddr:
			if !slices.Contains(cookies[cmd], cookie) {
				cookies[cmd] = append(cookies[cmd], cookie)
			}
		case slices.ContainsFunc(t.Relays, func(r topology.Relay) bool { return u.Dst == netip.AddrPortFrom(r.IP, r.NGPort) }):
			others = append(others, fmt.Sprintf("%s to %s", cmd, u.Dst))
		}
	}

	var offerErr, answerErr, deleteErr, otherErr, logErr error
	if n := len(cookies["offer"]); n != 1 {
		offerErr = fmt.Errorf("%d offers to %s, want 1", n, relay.Name)
	}
	if len(cookies["answer"]) == 0 {
		answerErr = fmt.Errorf("no answer to %s", relay.Name)
	}
	if len(cookies["delete"]) == 0 {
		deleteErr = fmt.Errorf("no delete to %s", relay.Name)
	}
	for _, cookie := range cookies["delete"] {
		r, ok := replies[cookie]
		if !ok || !bytes.Contains(r, []byte("6:result2:ok")) {
			deleteErr = errors.Join(deleteErr, fmt.Errorf("delete %s: no ok reply from %s", cookie, relay.Name))
		}
	}
	if len(others) > 0 {
		otherErr = fmt.Errorf("commands to other relays: %s", strings.Join(others, ", "))
	}
	// G0-READY shows the log covers Kamailio from its start, so an empty or
	// cut log cannot pass. A G0-FAIL marks every place where g0.cfg fails
	// closed.
	ready := false
	var fails []string
	for l := range strings.Lines(string(kamailioLog)) {
		ready = ready || strings.HasSuffix(strings.TrimSpace(l), "<script>: G0-READY")
		if i := strings.Index(l, "G0-FAIL"); i >= 0 {
			fails = append(fails, strings.TrimSpace(l[i:]))
		}
	}
	switch {
	case len(kamailioLog) == 0:
		logErr = errors.New("the kamailio log is empty")
	case !ready:
		logErr = errors.New("the kamailio log has no G0-READY")
	}
	if len(fails) > 0 {
		logErr = errors.Join(logErr, fmt.Errorf("kamailio logged %s", strings.Join(fails, "; ")))
	}
	return []Check{
		{Name: names[0], Err: offerErr}, {Name: names[1], Err: answerErr}, {Name: names[2], Err: deleteErr},
		{Name: names[3], Err: otherErr}, {Name: names[4], Err: logErr},
	}
}
