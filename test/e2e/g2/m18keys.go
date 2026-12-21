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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/offline"
)

// keyOffers are the offers of M18's keys variant, each with wrong dra-*
// keys: no request ID, a repeated one, protocol 3, a forged claim, and
// the claim and epoch of a relay drained before.
var keyOffers = []string{"missing", "repeated", "proto", "forged", "stale"}

// Keys is what M18's keys variant left: the entries of each offer by its
// name, the gate's reply to it, none if no reply came, Unsent why the
// offers were not sent, if they were not, and Records relay-1's gate
// journal after them.
type Keys struct {
	Entries map[string][][2]any
	Replies map[string][]byte
	Unsent  string
	Records []journal.Record
}

// KeysRefused judges m18-keys: the gate refused each offer for the key
// it breaks and journaled none of them, so none reached RTPengine.
// Offers that were not sent, or got no reply, void it.
func KeysRefused(k Keys) g1.Observation {
	if k.Unsent != "" {
		return g1.NewObservation("m18-keys", nil, []string{"the offers were not sent: " + k.Unsent})
	}
	var fails, voids []string
	for _, name := range keyOffers {
		want := refusal(name, k.Entries[name])
		switch r := k.Replies[name]; {
		case r == nil:
			voids = append(voids, fmt.Sprintf("the offer with %s keys got no reply", name))
		case errorReason(r) != want:
			fails = append(fails, fmt.Sprintf("the offer with %s keys got %q, not the error %q", name, r, want))
		}
		call := key(k.Entries[name], "call-id")
		if slices.ContainsFunc(k.Records, func(r journal.Record) bool { return r.CallID == call }) {
			fails = append(fails, fmt.Sprintf("the gate journaled the offer with %s keys, call %v", name, call))
		}
	}
	return g1.NewObservation("m18-keys", fails, voids)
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

// errorReason returns the error-reason of reply, an NG error reply
// after its cookie, or "" if reply is not one.
func errorReason(reply []byte) string {
	d := ngDict(reply)
	if d["result"] != "error" {
		return ""
	}
	r, _ := d["error-reason"].(string)
	return r
}

// ngDict returns the dictionary of reply, an NG message after its
// cookie, or nil if reply is not one.
func ngDict(reply []byte) map[string]any {
	_, rest, _ := bytes.Cut(reply, []byte(" "))
	v, n, err := offline.DecodeBencode(rest, 0)
	if d, ok := v.(map[string]any); ok && err == nil && n == len(rest) {
		return d
	}
	return nil
}

// readKeys reads the offers of M18's keys variant, their replies and
// relay-1's journal from dir.
func readKeys(dir string) (Keys, error) {
	k := Keys{Entries: map[string][][2]any{}}
	text, err := readTexts(dir, "keys-unsent")
	if err != nil {
		return k, err
	}
	if k.Unsent = text["keys-unsent"]; k.Unsent != "" {
		return k, nil
	}
	b, err := os.ReadFile(filepath.Join(dir, "keys-requests.json"))
	if err != nil {
		return k, err
	}
	for d := json.NewDecoder(bytes.NewReader(b)); d.More(); {
		var r struct {
			Name    string
			Entries [][2]any
		}
		if err := d.Decode(&r); err != nil {
			return k, fmt.Errorf("keys-requests.json: %w", err)
		}
		k.Entries[r.Name] = r.Entries
	}
	if k.Replies, err = readReplies(dir); err != nil {
		return k, err
	}
	k.Records, err = journal.Records(filepath.Join(dir, "ng.journal"))
	return k, err
}

// readReplies returns the reply to each request in ngsend.jsonl in dir,
// by the request's name, nil if none came.
func readReplies(dir string) (map[string][]byte, error) {
	f, err := os.Open(filepath.Join(dir, "ngsend.jsonl"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	replies := map[string][]byte{}
	s := bufio.NewScanner(f)
	for s.Scan() {
		var r struct {
			Name  string
			Reply []byte
		}
		if err := json.Unmarshal(s.Bytes(), &r); err != nil {
			return nil, fmt.Errorf("ngsend.jsonl: %w", err)
		}
		replies[r.Name] = r.Reply
	}
	return replies, s.Err()
}
