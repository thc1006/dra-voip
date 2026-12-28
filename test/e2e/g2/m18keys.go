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
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/offline"
)

// keyOffers are the offers of M18's keys variant, each with wrong dra-*
// keys: no request ID, a repeated one, protocol 3, a forged claim, and
// the claim and epoch of a relay drained before.
var keyOffers = []string{"missing", "repeated", "proto", "forged", "stale"}

// Keys is what M18's keys variant, or NG02, left: the entries of each
// offer by its name, the gate's reply to each one sent, nil if none came,
// Last the last one the sender has a record of, Unsent why the sender's
// record is not whole, if it is not, Records relay-1's gate journal after
// them, and NoJournal why that is not whole, if it is not.
type Keys struct {
	Entries   map[string][][2]any
	Replies   map[string][]byte
	Last      string
	Unsent    string
	Records   []journal.Record
	NoJournal string
}

// KeysRefused judges m18-keys: the gate refused each offer for the key
// it breaks and journaled none of them, so none reached RTPengine. It
// fails when an offer was journaled, got another answer, or got no
// reply, unless that is the last one of a sender that failed. A sender
// that failed, an offer that it or the driver has no record of, and a
// journal that is not whole void it.
func KeysRefused(k Keys) g1.Observation {
	var fails []string
	voids := append(k.holes(), k.unknown(keyOffers...)...)
	for _, name := range keyOffers {
		fail, void := k.unrefused(name, "the offer with "+name+" keys", refusal(name, k.Entries[name]))
		fails, voids = append(fails, fail...), append(voids, void...)
		call := key(k.Entries[name], "call-id")
		if slices.ContainsFunc(k.Records, func(r journal.Record) bool { return r.CallID == call }) {
			fails = append(fails, fmt.Sprintf("the gate journaled the offer with %s keys, call %v", name, call))
		}
	}
	return g1.NewObservation("m18-keys", fails, voids)
}

// holes says why the records of the offers and of the journal are not whole.
func (k Keys) holes() []string {
	var voids []string
	if k.Unsent != "" {
		voids = append(voids, "the sender's record of the offers is not whole: "+k.Unsent)
	}
	if k.NoJournal != "" {
		voids = append(voids, "relay-1's journal: "+k.NoJournal)
	}
	return voids
}

// unknown says which of the offers names have no entries, so that their
// calls and the errors they call for are not known.
func (k Keys) unknown(names ...string) []string {
	var voids []string
	for _, name := range names {
		if len(k.Entries[name]) == 0 {
			voids = append(voids, "the driver's record of the requests has no offer "+name)
		}
	}
	return voids
}

// unrefused says why the reply to offer name, called what, is not the
// error want, or why that is not known.
func (k Keys) unrefused(name, what, want string) (fails, voids []string) {
	switch r, sent := k.Replies[name]; {
	case !sent:
		voids = append(voids, "the sender has no record of "+what)
	// The sender goes on only after a reply, or none to three tries:
	// just its last offer may not have got them all.
	case r == nil && k.Unsent != "" && name == k.Last: // void already
	case r == nil:
		fails = append(fails, what+" got no reply")
	case len(k.Entries[name]) == 0 && ErrorReason(r) != "": // void already
	case ErrorReason(r) != want:
		fails = append(fails, fmt.Sprintf("%s got %q, not the error %q", what, r, want))
	}
	return fails, voids
}

// refusal returns the error-reason the gate gives the offer name of
// M18's keys variant, from its entries.
func refusal(name string, entries [][2]any) string {
	switch name {
	case "missing":
		return "no dra-request-id"
	case "repeated":
		return `key "dra-request-id" repeated`
	case "proto":
		return fmt.Sprintf("dra-proto %v not supported", key(entries, "dra-proto"))
	}
	return fmt.Sprintf("claim %v, epoch %v not this gate's", key(entries, "dra-claim-uid"), key(entries, "dra-relay-epoch"))
}

// key returns the value of the first of entries with key k.
func key(entries [][2]any, k string) any {
	for _, e := range entries {
		if e[0] == k {
			return e[1]
		}
	}
	return nil
}

// ErrorReason returns the error-reason of reply, an NG error reply
// after its cookie, or "" if reply is not one.
func ErrorReason(reply []byte) string {
	d := NGDict(reply)
	if d["result"] != "error" {
		return ""
	}
	r, _ := d["error-reason"].(string)
	return r
}

// NGDict returns the dictionary of reply, an NG message after its
// cookie, or nil if reply is not one.
func NGDict(reply []byte) map[string]any {
	_, rest, _ := bytes.Cut(reply, []byte(" "))
	v, n, err := offline.DecodeBencode(rest, 0)
	if d, ok := v.(map[string]any); ok && err == nil && n == len(rest) {
		return d
	}
	return nil
}

// readKeys reads the offers of m18.sh's part, keys or ng02, their replies
// and relay-1's journal from dir.
func readKeys(dir, part string) Keys {
	k := Keys{Entries: map[string][][2]any{}}
	// The driver writes a line once the sender ended, empty if all went well.
	unsent, err := os.ReadFile(filepath.Join(dir, part+"-unsent.txt"))
	k.Unsent = strings.TrimSpace(string(unsent))
	if err != nil || !strings.HasSuffix(string(unsent), "\n") {
		k.Unsent = part + "-unsent.txt is missing or cut"
	}
	// An offer that it lacks, or lacks a part of, is unknown.
	b, _ := os.ReadFile(filepath.Join(dir, part+"-requests.json"))
	for d := json.NewDecoder(bytes.NewReader(b)); d.More(); {
		var r struct {
			Name    string
			Entries [][2]any
		}
		if err := d.Decode(&r); err != nil {
			break
		}
		k.Entries[r.Name] = r.Entries
	}
	k.Records, k.NoJournal = wholeJournal(filepath.Join(dir, "ng.journal"))
	k.Replies, k.Last = readReplies(filepath.Join(dir, "ngsend.jsonl"), &k.Unsent)
	return k
}

// readReplies returns the reply to each request in file, ngsend's output,
// by the request's name, nil if none came, and the name in the last
// record. A record that does not read ends the replies, without a last
// name. Why it does not, or why the file does not, goes into unsent,
// unless that has why ngsend failed.
func readReplies(file string, unsent *string) (map[string][]byte, string) {
	name := filepath.Base(file)
	f, err := os.Open(file)
	if err != nil {
		*unsent = cmp.Or(*unsent, name+" was not read")
		return nil, ""
	}
	defer func() { _ = f.Close() }()
	replies, last := map[string][]byte{}, ""
	s := bufio.NewScanner(f)
	for s.Scan() {
		var r struct {
			Name  string
			Reply []byte
		}
		if err := json.Unmarshal(s.Bytes(), &r); err != nil {
			*unsent = cmp.Or(*unsent, name+": "+err.Error())
			return replies, ""
		}
		replies[r.Name], last = r.Reply, r.Name
	}
	if err := s.Err(); err != nil {
		*unsent = cmp.Or(*unsent, name+": "+err.Error())
		return replies, ""
	}
	return replies, last
}
