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
	"errors"
	"fmt"
	"io"
)

// A request is one NG message, its entries in the order given.
type request struct {
	name    string
	entries []entry
}

// An entry is one key and value of a request.
type entry struct{ key, val string }

// readRequests reads the requests file of the usage text from r.
func readRequests(r io.Reader) ([]request, error) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var reqs []request
	for {
		var in struct {
			Name    string
			Entries [][]any
		}
		err := dec.Decode(&in)
		if errors.Is(err, io.EOF) {
			return reqs, nil
		}
		if err != nil {
			return nil, fmt.Errorf("request %d: %w", len(reqs)+1, err)
		}
		r := request{name: in.Name}
		for _, e := range in.Entries {
			var k, v string
			ok := len(e) == 2
			if ok {
				k, ok = e[0].(string)
			}
			if ok {
				v, ok = e[1].(string)
			}
			if !ok {
				return nil, fmt.Errorf("request %s: entry %v is not a key and a string", in.Name, e)
			}
			r.entries = append(r.entries, entry{k, v})
		}
		reqs = append(reqs, r)
	}
}

// encode returns the NG message of entries under cookie: a bencoded
// dictionary of the entries in their order, repeated keys kept.
func encode(cookie string, entries []entry) []byte {
	b := append([]byte(cookie+" "), 'd')
	for _, e := range entries {
		b = fmt.Appendf(b, "%d:%s%d:%s", len(e.key), e.key, len(e.val), e.val)
	}
	return append(b, 'e')
}
