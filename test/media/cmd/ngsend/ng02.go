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

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"time"
)

// ng02 returns the requests of NG02 that the gate of claim and epoch must
// refuse at its key check, 200 ms apart, each an offer of its own call-id
// ng02-N-nonce. other is another relay's Claim UID and epoch. Request 10,
// C's offer reused with other content, is not among them.
func ng02(claim, epoch string, other [2]string, nonce string) []request {
	var reqs []request
	for n, change := range []func([]entry) []entry{
		1: drop("dra-request-id"),
		2: drop("dra-claim-uid"),
		3: drop("dra-relay-epoch"),
		4: drop("dra-proto"),
		5: repeat("dra-request-id", "again"),
		6: repeat("dra-relay-epoch", other[1]),
		7: repeat("call-id", "again"),
		8: set("dra-proto", "3"),
		9: set("dra-relay-epoch", other[1]),
		11: func(e []entry) []entry {
			return set("dra-relay-epoch", other[1])(set("dra-claim-uid", other[0])(e))
		},
	} {
		if change == nil {
			continue
		}
		id := fmt.Sprintf("ng02-%d-%s", n, nonce)
		reqs = append(reqs, request{name: fmt.Sprint(n), at: time.Duration(len(reqs)) * 200 * time.Millisecond, entries: change([]entry{
			{"command", "offer"}, {"call-id", id}, {"from-tag", "ng02"}, {"dra-proto", "2"},
			{"dra-claim-uid", claim}, {"dra-relay-epoch", epoch}, {"dra-request-id", id},
		})})
	}
	return reqs
}

func drop(key string) func([]entry) []entry {
	return func(e []entry) []entry { return slices.DeleteFunc(e, func(x entry) bool { return x.key == key }) }
}

// repeat adds key again, with val; the gate refuses a repeated key
// wherever it is.
func repeat(key, val string) func([]entry) []entry {
	return func(e []entry) []entry { return append(e, entry{key, val}) }
}

func set(key, val string) func([]entry) []entry {
	return func(e []entry) []entry {
		e[slices.IndexFunc(e, func(x entry) bool { return x.key == key })].val = val
		return e
	}
}

// writeRequests writes reqs to w in the requests file's format.
func writeRequests(w io.Writer, reqs []request) error {
	enc := json.NewEncoder(w)
	for _, r := range reqs {
		out := struct {
			Name    string  `json:"name"`
			At      string  `json:"at"`
			Entries [][]any `json:"entries"`
		}{Name: r.name, At: r.at.String()}
		for _, e := range r.entries {
			out.Entries = append(out.Entries, []any{e.key, e.val})
		}
		if err := enc.Encode(out); err != nil {
			return err
		}
	}
	return nil
}
