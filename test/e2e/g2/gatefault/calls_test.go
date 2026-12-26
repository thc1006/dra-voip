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

package gatefault

import (
	"fmt"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/journal"
)

func TestCalls(t *testing.T) {
	for _, tc := range []struct {
		name, result, reason string
		mod                  func(c *labCall)
	}{
		{"taken over", "holds", "", func(*labCall) {}},
		{"R answered the offer, as in M11", "holds", "", func(c *labCall) {
			c.journals = [][]journal.Record{answered("11", "c1"), nil}
			c.caller, c.sent = 1100, 1199
		}},
		{"two relays answered", "fail", "2 relays answered", func(c *labCall) { c.journals[0] = answered("11", "c1") }},
		{"no UA log of a call", "void", "no UA log has call c3", func(c *labCall) { c.journals[1] = append(c.journals[1], answered("12", "c3")...) }},
		{"caller outside the block", "fail", "the caller got audio", func(c *labCall) { c.caller = 1150 }},
		{"callee outside the block", "fail", "the callee got audio", func(c *labCall) { c.sent = 1300 }},
		{"no audio for the caller", "fail", "the caller got no audio stream", func(c *labCall) { c.caller = 0 }},
		{"no audio for the callee", "fail", "the callee got no audio stream", func(c *labCall) { c.sent = 0 }},
		{"offer for another set", "fail", "got request h-2-12-o", func(c *labCall) { c.epochs[1].Spec.SetID, c.blocks[1].KamailioSetID = 13, 13 }},
		{"RelayEpoch of another set", "fail", "its RelayEpoch has set 13", func(c *labCall) { c.epochs[1].Spec.SetID = 13 }},
		{"not in R's journal", "fail", "R's journal has no request", func(c *labCall) { c.journals[0] = nil }},
		{"no relay took over", "fail", "0 relays answered", func(c *labCall) { c.journals[1] = nil }},
		{"no reply of the next relay", "fail", "no reply to the offer", func(c *labCall) { c.journals[1] = c.journals[1][:1] }},
		{"no relay of R's epoch", "void", "no RelayEpoch and journal of R's epoch e0", func(c *labCall) { c.epochs[0].Spec.Epoch, c.journals[0] = "e9", nil }},
		{"the fault hit another call", "void", "no UA log has call c2", func(c *labCall) { c.hit, c.journals[0] = "c2", nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, dir := passed(), t.TempDir()
			tc.mod(&c)
			c.write(t, dir)
			if o := Calls(dir); string(o.Result) != tc.result || !strings.Contains(fmt.Sprint(o.Reasons), tc.reason) {
				t.Errorf("Calls() = %+v, want %s for %q", o, tc.result, tc.reason)
			}
		})
	}
}
