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
	"strings"

	"github.com/thc1006/dra-voip/test/media/offline"
)

// staleQuery is a line of stale.jsonl: the reply of the relay that serves
// Block to a query under the Claim UID and epoch of the relay before it.
type staleQuery struct {
	Block    string `json:"block"`
	ClaimUID string `json:"claimUID"`
	Epoch    string `json:"epoch"`
	Stale    string `json:"stale"`
}

// notHere is in the reason with which a gate refuses another epoch.
const notHere = "not this gate's"

// staleRefused checks that a block's next relay refused each query of an
// epoch that ended there.
func staleRefused(dir string, f *findings) {
	queries, err := readLines[staleQuery](dir, "stale.jsonl")
	if err != nil || len(queries) == 0 {
		f.voidf("%d queries under a stale epoch: %v", len(queries), err)
	}
	for _, q := range queries {
		v, _, _ := offline.DecodeBencode([]byte(q.Stale), 0)
		d, _ := v.(map[string]any)
		result, _ := d["result"].(string)
		why, _ := d["error-reason"].(string)
		switch {
		case result == "":
			f.voidf("no answer on %s to a query of ended epoch %s", q.Block, q.Epoch)
		case !strings.Contains(why, notHere):
			f.failf("the relay on %s answered a query of ended epoch %s with %s %q", q.Block, q.Epoch, result, why)
		}
	}
}
