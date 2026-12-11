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
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/ids"
)

// ngCommands are the commands the gate sends on; it answers ping itself.
var ngCommands = []string{"answer", "delete", "offer", "query"}

// ngKeys are the keys the gate sends on: Kamailio 6.1.6's for the v0.1 profile.
var ngKeys = []string{"call-id", "command", "flags", "from-tag", "received-from", "replace", "sdp", "sip-message-type", "supports", "to-tag"}

// ngDeadline bounds the wait for a reply; Kamailio waits 1000 ms by default.
const ngDeadline = 500 * time.Millisecond

// ngDrain bounds the further wait for a reply whose outcome is unknown.
const ngDrain = 2 * time.Second

// draKeys are the keys the gate checks and does not send on.
var draKeys = []string{"dra-claim-uid", "dra-proto", "dra-relay-epoch", "dra-request-id"}

// epochGate is the gate of one epoch under protocol 2. It answers ping
// itself, checks the dra-* keys of each other request against its Claim
// UID and epoch, and sends the request on without them, under a cookie of
// its own. A request ID is sent once; the gate answers it again from done.
// Past deadline the outcome is unknown; past drain more, so is the framing.
type epochGate struct {
	claim           string
	epoch           ids.EpochID
	backend         ngBackend
	deadline, drain time.Duration
	sent            int // requests sent, which number the cookies
	done            map[string]result
}

// newEpochGate returns the gate of epoch for claim, with the default bounds.
func newEpochGate(claim string, epoch ids.EpochID, backend ngBackend) *epochGate {
	return &epochGate{claim: claim, epoch: epoch, backend: backend, deadline: ngDeadline, drain: ngDrain, done: map[string]result{}}
}

// result is the reply to a request ID and the hash of its request.
type result struct {
	hash  [sha256.Size]byte
	reply any
}

// handle answers a request from Kamailio.
func (g *epochGate) handle(_ string, req any, reply func(any)) error {
	cmd, id, d, err := g.check(req)
	if err != nil {
		reply(g.refuse(err))
		return nil
	}
	if cmd == "ping" {
		reply(dict{{"result", "pong"}})
		return nil
	}
	h := payloadHash(cmd, d)
	if r, ok := g.done[id]; ok {
		if r.hash != h {
			reply(g.refuse(fmt.Errorf("request ID %q reused with other content", id)))
			return nil
		}
		reply(r.reply)
		return nil
	}
	g.sent++
	// RTPengine answers a cookie it has seen from its cache.
	cookie := g.epoch.String() + "-" + strconv.Itoa(g.sent)
	msg, err := encodeRequest(cookie, d)
	if err != nil {
		return err
	}
	if err := g.backend.conn.SetDeadline(time.Now().Add(g.deadline + g.drain)); err != nil {
		return err
	}
	// Kamailio hears of an unknown outcome before its own wait ends, so it
	// keeps the relay in use; the reply, if it comes, is still recorded.
	expired := errorReply(fmt.Errorf("no NG reply within %v, outcome unknown", g.deadline))
	unknown := time.AfterFunc(g.deadline, func() { reply(expired) })
	r, err := g.backend.exchange(cookie, msg)
	late := !unknown.Stop()
	if errors.Is(err, errReplyOver) {
		r, err = errorReply(err), nil
	}
	if err != nil {
		return err
	}
	g.done[id] = result{h, r}
	if late {
		g.backend.log.Warn("NG reply after the deadline, recorded", "request", id)
		return nil
	}
	reply(r)
	return nil
}

// refuse logs why the gate refuses a request and returns the reply to it.
func (g *epochGate) refuse(err error) dict {
	g.backend.log.Warn("NG request refused", "err", err)
	return errorReply(err)
}

// payloadHash is what requests with one request ID share: their keys in
// sorted order, for a delete only call-id and from-tag, since Kamailio sets
// a delete's sip-message-type from the message at hand.
func payloadHash(cmd string, d dict) [sha256.Size]byte {
	d = slices.Clone(d)
	if cmd == "delete" {
		d = slices.DeleteFunc(d, func(e entry) bool { return e.key != "call-id" && e.key != "from-tag" })
	}
	slices.SortFunc(d, func(a, b entry) int { return strings.Compare(a.key, b.key) })
	return sha256.Sum256(appendValue(nil, d))
}

// check returns the command and request ID of req and req without its dra-*
// keys, or why the gate refuses req.
func (g *epochGate) check(req any) (cmd, id string, out dict, err error) {
	d, ok := req.(dict)
	if !ok {
		return "", "", nil, errors.New("request is not a dictionary")
	}
	keys := map[string]any{}
	for _, e := range d {
		if _, ok := keys[e.key]; ok {
			return "", "", nil, fmt.Errorf("key %q repeated", e.key)
		}
		keys[e.key] = e.val
		switch {
		case slices.Contains(ngKeys, e.key):
			out = append(out, e)
		case !slices.Contains(draKeys, e.key):
			return "", "", nil, fmt.Errorf("key %q not allowed", e.key)
		}
	}
	cmd, _ = keys["command"].(string)
	if cmd == "ping" {
		return cmd, "", out, nil
	}
	if !slices.Contains(ngCommands, cmd) {
		return "", "", nil, fmt.Errorf("command %q not allowed", cmd)
	}
	if keys["dra-proto"] != "2" {
		return "", "", nil, fmt.Errorf("dra-proto %v not supported", keys["dra-proto"])
	}
	if keys["dra-claim-uid"] != g.claim || keys["dra-relay-epoch"] != g.epoch.String() {
		return "", "", nil, fmt.Errorf("claim %v, epoch %v not this gate's", keys["dra-claim-uid"], keys["dra-relay-epoch"])
	}
	for _, k := range []string{"dra-request-id", "call-id", "from-tag"} {
		if s, _ := keys[k].(string); s == "" {
			return "", "", nil, fmt.Errorf("no %s", k)
		}
	}
	id, _ = keys["dra-request-id"].(string)
	return cmd, id, out, nil
}
