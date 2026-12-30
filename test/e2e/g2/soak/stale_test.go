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

package soak

import (
	"testing"
)

func staleFiles(_ *testing.T, f files) {
	f["stale.jsonl"] = `{"block":"b1","claimUID":"u1","epoch":"e-u1","stale":"d12:error-reason21:claim not this gate's6:result5:errore"}` + "\n"
}

func TestStaleRefused(t *testing.T) {
	for _, tc := range []runCase{
		{name: "a stale epoch taken", change: replace("stale.jsonl", "d12:error-reason21:claim not this gate's6:result5:errore", "d6:result2:oke"),
			kind: "soak-stale-refused", result: "fail", want: "answered a query of ended epoch e-u1 with ok"},
		{name: "a stale epoch refused for the call", change: replace("stale.jsonl", "d12:error-reason21:claim not this gate's", "d12:error-reason9:never saw"),
			kind: "soak-stale-refused", result: "fail", want: `with error "never saw"`},
		{name: "no answer to a stale epoch", change: replace("stale.jsonl", "d12:error-reason21:claim not this gate's6:result5:errore", ""),
			kind: "soak-stale-refused", result: "void", want: "no answer on b1"},
		{name: "no stale query", change: remove("stale.jsonl"), kind: "soak-stale-refused", result: "void", want: "0 queries"},
	} {
		t.Run(tc.name, tc.run)
	}
}
