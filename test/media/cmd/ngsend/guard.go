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
	"fmt"
	"slices"
)

// A guard keeps ngsend from ending a gate. A request that passes the
// gate's key check and is not an offer, for a call-id the gate never saw,
// reads to the gate as state it lost, and the gate exits. The guard models
// only part of that check, so it errs toward refusing.
type guard struct {
	claim, epoch string
	known        []string
}

// check returns an error when g refuses r.
func (g guard) check(r request) error {
	keys := map[string]any{}
	for _, e := range r.entries {
		if _, ok := keys[e.key]; ok {
			return nil // the gate refuses a repeated key
		}
		keys[e.key] = e.val
	}
	for _, k := range []string{"dra-request-id", "call-id", "from-tag"} {
		if s, _ := keys[k].(string); s == "" {
			return nil
		}
	}
	call := keys["call-id"].(string)
	if keys["dra-proto"] != "2" || keys["dra-claim-uid"] != g.claim || keys["dra-relay-epoch"] != g.epoch ||
		keys["command"] == "offer" || slices.Contains(g.known, call) {
		return nil
	}
	return fmt.Errorf("request %s: a %v for call-id %q, which the gate never saw, would end the gate", r.name, keys["command"], call)
}
