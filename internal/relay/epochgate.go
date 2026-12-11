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

package relay

import (
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/thc1006/dra-voip/internal/ids"
)

// ngCommands are the commands the gate sends on; it answers ping itself.
var ngCommands = []string{"answer", "delete", "offer", "query"}

// ngKeys are the keys the gate sends on: Kamailio 6.1.6's for the v0.1 profile.
var ngKeys = []string{"call-id", "command", "flags", "from-tag", "received-from", "replace", "sdp", "sip-message-type", "supports", "to-tag"}

// draKeys are the keys the gate checks and does not send on.
var draKeys = []string{"dra-claim-uid", "dra-proto", "dra-relay-epoch", "dra-request-id"}

// epochGate is the gate of one epoch under protocol 2. It answers ping
// itself, checks the dra-* keys of each other request against its Claim
// UID and epoch, and sends the request on without them, under a cookie of
// its own.
type epochGate struct {
	claim   string
	epoch   ids.EpochID
	backend ngBackend
	sent    int // requests sent, which number the cookies
}

// handle returns the reply to a request from Kamailio.
func (g *epochGate) handle(_ string, req any) (any, error) {
	cmd, d, err := g.check(req)
	if err != nil {
		g.backend.log.Warn("NG request refused", "err", err)
		return dict{{"result", "error"}, {"error-reason", err.Error()}}, nil
	}
	if cmd == "ping" {
		return dict{{"result", "pong"}}, nil
	}
	g.sent++
	// RTPengine answers a cookie it has seen from its cache.
	return g.backend.exchange(g.epoch.String()+"-"+strconv.Itoa(g.sent), d)
}

// check returns the command of req and req without its dra-* keys, or why
// the gate refuses req.
func (g *epochGate) check(req any) (string, dict, error) {
	d, ok := req.(dict)
	if !ok {
		return "", nil, errors.New("request is not a dictionary")
	}
	keys := map[string]any{}
	var out dict
	for _, e := range d {
		if _, ok := keys[e.key]; ok {
			return "", nil, fmt.Errorf("key %q repeated", e.key)
		}
		keys[e.key] = e.val
		switch {
		case slices.Contains(ngKeys, e.key):
			out = append(out, e)
		case !slices.Contains(draKeys, e.key):
			return "", nil, fmt.Errorf("key %q not allowed", e.key)
		}
	}
	cmd, _ := keys["command"].(string)
	if cmd == "ping" {
		return cmd, out, nil
	}
	if !slices.Contains(ngCommands, cmd) {
		return "", nil, fmt.Errorf("command %q not allowed", cmd)
	}
	if keys["dra-proto"] != "2" {
		return "", nil, fmt.Errorf("dra-proto %v not supported", keys["dra-proto"])
	}
	if keys["dra-claim-uid"] != g.claim || keys["dra-relay-epoch"] != g.epoch.String() {
		return "", nil, fmt.Errorf("claim %v, epoch %v not this gate's", keys["dra-claim-uid"], keys["dra-relay-epoch"])
	}
	for _, k := range []string{"dra-request-id", "call-id", "from-tag"} {
		if s, _ := keys[k].(string); s == "" {
			return "", nil, fmt.Errorf("no %s", k)
		}
	}
	return cmd, out, nil
}
