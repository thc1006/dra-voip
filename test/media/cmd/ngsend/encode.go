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
	"time"
)

// A request is one NG message, its entries in the order given, sent no
// earlier than at from the start, or a datagram captured, sent as it is.
type request struct {
	name     string
	at       time.Duration
	entries  []entry
	captured []byte
}

// An entry is one key and value of a request. A value is a string or a
// list of values, as a Kamailio offer's flags are.
type entry struct {
	key string
	val any
}

// readRequests reads the requests file of the usage text from r.
func readRequests(r io.Reader) ([]request, error) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var reqs []request
	for {
		var in struct {
			Name    string
			At      string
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
		if in.At != "" {
			if r.at, err = time.ParseDuration(in.At); err != nil {
				return nil, fmt.Errorf("request %s: %w", in.Name, err)
			}
		}
		for _, e := range in.Entries {
			var k string
			ok := len(e) == 2
			if ok {
				k, ok = e[0].(string)
			}
			if !ok || !valid(e[1]) {
				return nil, fmt.Errorf("request %s: entry %v is not a key and a string or list", in.Name, e)
			}
			r.entries = append(r.entries, entry{k, e[1]})
		}
		reqs = append(reqs, r)
	}
}

// valid reports whether v, read from JSON, is a string or a list of
// valid values.
func valid(v any) bool {
	l, ok := v.([]any)
	if !ok {
		_, ok = v.(string)
		return ok
	}
	for _, x := range l {
		if !valid(x) {
			return false
		}
	}
	return true
}

// encode returns the NG message of entries under cookie: a bencoded
// dictionary of the entries in their order, repeated keys kept.
func encode(cookie string, entries []entry) []byte {
	b := append([]byte(cookie+" "), 'd')
	for _, e := range entries {
		b = appendValue(appendValue(b, e.key), e.val)
	}
	return append(b, 'e')
}

func appendValue(b []byte, v any) []byte {
	l, ok := v.([]any)
	if !ok {
		s := v.(string)
		return fmt.Appendf(b, "%d:%s", len(s), s)
	}
	b = append(b, 'l')
	for _, x := range l {
		b = appendValue(b, x)
	}
	return append(b, 'e')
}
