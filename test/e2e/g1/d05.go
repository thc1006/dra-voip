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

package g1

import (
	"cmp"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"time"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/state"
)

// Held is what a node held at one step: the SHA-256 of each file under
// its CDI and claims directories by path, or "socket", the entries of
// claims.granted and claims.revoked by claim UID, the open grant intents
// by claim UID, its blocks' records and the devices it publishes, as
// JSON, by name.
type Held struct {
	Files            map[string]string
	Granted, Revoked map[string]state.ClaimEntry
	Grants           map[string]state.Intent
	Blocks           map[string]state.BlockRecord
	Devices          map[string]string
}

// fileSums is a shell script that prints the SHA-256 of each file under
// the directories $@ as sha256sum does, and "socket  PATH" for each
// socket. It leaves out a directory that is not there and a file that is
// gone by the time it is read.
const fileSums = `for d; do
	test ! -d "$d" || find "$d" -mindepth 1 \
		\( -type f -exec sh -c 'for f; do sha256sum "$f" || test ! -e "$f" || exit; done' sh {} + \) \
		-o \( -type s -printf 'socket  %p\n' \) || exit
done`

// Unprepared is what D05 measured on a node where the claim UID of
// relay-1 was unprepared while the claim Other of relay-2 held a block:
// the node before, at each step after the Unprepare, and its event
// record. In claim-deleted, Deleted is when the test first saw relay-1's
// claim gone from the API, so after its delete. In relay-alive, First is
// when the measure of Steps[0] began. Alive is whether
// relay-1's container ran, the same one, until Steps[0] was measured,
// and Ended whether relay-1 had ended by the last step; Unseen is why
// relay-1's end was not seen, and Last when the last step was measured.
type Unprepared struct {
	Variant      string
	UID, Other   string
	Before       Held
	Steps        []Held
	Record       []events.Event
	Deleted      time.Time
	First        time.Time
	Last         time.Time
	Alive, Ended bool
	Unseen       error
}

// OwnEffects judges d05-own-effects-only: by the first step the
// Unprepare removed relay-1's CDI spec, recorded its revocation and
// cleared its block's holder, and at no step did any file of another
// claim, or relay-2's grant, block record or device, change. relay-2's
// device is judged only if it was measured before with the taint
// dra.voip/state=Starting:NoSchedule, which a Ready G1 relay's block
// keeps: the relay never confirms its start. In relay-alive, relay-1's own
// effects are not judged if its first Unprepare came after First.
func OwnEffects(u Unprepared) Observation {
	c := check{kind: "d05-own-effects-only"}
	spec := path.Join(files.CDIDir, files.CDIFileName(u.UID))
	mine, other := u.Before.Granted[u.UID], u.Before.Granted[u.Other]
	if u.Before.Files[spec] == "" || u.Before.Files[path.Join(files.CDIDir, files.CDIFileName(u.Other))] == "" ||
		mine.Block == "" || other.Block == "" || u.Before.Devices[other.Block] == "" || len(u.Steps) == 0 {
		c.voidf("observation-requirement", "claims %s and %s, their specs, blocks and relay-2's device were not all measured before, or nothing after",
			u.UID, u.Other)
		return c.done()
	}
	at, done, failed := unprepared(&c, u.Record, u.UID)
	switch {
	case len(c.void) > 0: // the record is not whole
	case at == 0 && !done && failed == "":
		c.unanswered(u.Record, u.UID, u.Last)
	case u.Variant == "claim-deleted" && (u.Deleted.IsZero() || at <= u.Deleted.UnixNano()):
		c.voidf("environment-assumption", "claim %s was unprepared at %s, not after it was seen gone (%s)",
			u.UID, time.Unix(0, at).UTC().Format(time.RFC3339Nano), u.Deleted.UTC().Format(time.RFC3339Nano))
	case !done && failed == "":
		c.unanswered(u.Record, u.UID, u.Last)
	case !done && c.covers(u.Record, u.Last):
		c.fail("no Unprepare of claim %s succeeded, the last got %q", u.UID, failed)
	}
	if u.late(at) {
		// The test's own Unprepare did not reach the node; kubelet's came later.
		c.voidf("observation-requirement", "claim %s was first unprepared at %s, after the measure of the first step began at %s",
			u.UID, time.Unix(0, at).UTC().Format(time.RFC3339Nano), u.First.UTC().Format(time.RFC3339Nano))
		done = false
	}
	var dev resourceapi.Device
	starting := json.Unmarshal([]byte(u.Before.Devices[other.Block]), &dev) == nil && DeviceState(dev) == "Starting"
	if !starting {
		c.voidf("precondition", "relay-2's device %s was not published as Starting before the Unprepare", other.Block)
	}
	first := u.Steps[0]
	if _, ok := first.Files[spec]; ok && done {
		c.fail("relay-1's CDI spec %s is left after its Unprepare", spec)
	}
	if _, ok := first.Revoked[u.UID]; !ok && done {
		c.fail("claim %s is not in claims.revoked after its Unprepare", u.UID)
	}
	if b := first.Blocks[mine.Block]; b.ClaimUID == u.UID && done {
		c.fail("block %s is still held by claim %s after its Unprepare", mine.Block, u.UID)
	}
	for i, s := range u.Steps {
		for p, sum := range u.Before.Files {
			if !strings.Contains(p, u.UID) && s.Files[p] != sum {
				c.fail("step %d: %s is %q, was %q", i+1, p, s.Files[p], sum)
			}
		}
		if !same(s.Granted[u.Other], other) || !same(s.Blocks[other.Block], u.Before.Blocks[other.Block]) {
			c.fail("step %d: relay-2's grant or block record changed: %+v, %+v", i+1, s.Granted[u.Other], s.Blocks[other.Block])
		}
		if starting && s.Devices[other.Block] != u.Before.Devices[other.Block] {
			c.fail("step %d: relay-2's device %s is %s, was %s", i+1, other.Block, s.Devices[other.Block], u.Before.Devices[other.Block])
		}
	}
	return c.done()
}

// unprepared returns when the node's first Unprepare of uid started,
// whether one of uid succeeded, and the error of the last that did not; c
// is void when the record is not whole.
func unprepared(c *check, record []events.Event, uid string) (at int64, done bool, failed string) {
	c.untilGap(record, ofClaim(uid))
	for _, e := range record {
		var d struct {
			Claims       []string
			Claim, Error string
		}
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		switch {
		case e.Kind == "unprepare" && at == 0 && slices.Contains(d.Claims, uid):
			at = e.Realtime
		case e.Kind == "unprepare-result" && d.Claim == uid:
			done, failed = done || d.Error == "", cmp.Or(d.Error, failed)
		}
	}
	return at, done, failed
}

// same reports whether a and b are equal as JSON.
func same(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}

// late reports whether the first Unprepare, at at, came only after the
// measure of the first step of relay-alive began.
func (u Unprepared) late(at int64) bool { return u.Variant == "relay-alive" && at > u.First.UnixNano() }

// ConfigKept judges d05-config-kept-while-alive: relay-1's config
// directory, its endpoint.json and the node's socket, stayed as they were
// while relay-1 ran after its Unprepare, and was gone once it ended. A first
// step from before the Unprepare voids it, as does a record without one.
func ConfigKept(u Unprepared) Observation {
	c := check{kind: "d05-config-kept-while-alive"}
	dir := path.Join(files.ClaimsDir, u.UID) + "/"
	kept := []string{dir + files.EndpointName, dir + files.SocketName}
	switch {
	case !u.Alive:
		c.voidf("environment-assumption", "relay-1 did not run until its config directory was measured after the Unprepare")
		return c.done()
	case !u.Ended && u.Unseen != nil:
		c.voidf("observation-requirement", "relay-1's end was not seen: %v", u.Unseen)
		return c.done()
	case !u.Ended:
		c.voidf("environment-assumption", "relay-1 had not ended by the last step")
		return c.done()
	case len(u.Steps) < 2 || u.Before.Files[kept[0]] == "" || u.Before.Files[kept[1]] == "":
		c.voidf("observation-requirement", "relay-1's config directory was not measured before and at two steps after")
		return c.done()
	}
	switch at, _, _ := unprepared(new(check), u.Record, u.UID); {
	case at == 0:
		c.voidf("observation-requirement", "the record of dra-voip-node has no unprepare event of claim %s", u.UID)
	case u.late(at):
		c.voidf("observation-requirement", "relay-1's config directory was measured before the first Unprepare of claim %s", u.UID)
	}
	for p, sum := range u.Before.Files {
		if strings.HasPrefix(p, dir) && u.Steps[0].Files[p] != sum {
			c.fail("%s is %q while relay-1 runs, was %q", p, u.Steps[0].Files[p], sum)
		}
	}
	for p := range u.Steps[len(u.Steps)-1].Files {
		if strings.HasPrefix(p, dir) {
			c.fail("%s is left after relay-1 ended", p)
		}
	}
	return c.done()
}
