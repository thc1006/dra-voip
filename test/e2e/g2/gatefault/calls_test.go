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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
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

// A call that g0run gave up before X counts as the others do.
func TestCallsGivenUp(t *testing.T) {
	for _, tc := range []struct {
		name, result string
		kept         []string // the UAs whose log of it is kept
	}{
		{"both logs", "holds", []string{"ua-a", "ua-b"}},
		{"only the caller's", "void", []string{"ua-a"}},
		{"no log", "void", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, c := t.TempDir(), passed()
			c.journals[1] = append(answered("12", "c0"), c.journals[1]...)
			c.write(t, dir)
			for _, ua := range tc.kept {
				out := filepath.Join(dir, "x-1", ua, "out")
				b, err := os.ReadFile(filepath.Join(out, "pjsua.log"))
				b = bytes.ReplaceAll(b, []byte("Call-ID: c1"), []byte("Call-ID: c0"))
				if err := errors.Join(err, os.Mkdir(out+"-1", 0o755), os.WriteFile(filepath.Join(out+"-1", "pjsua.log"), b, 0o644)); err != nil {
					t.Fatal(err)
				}
			}
			if o := Calls(dir); string(o.Result) != tc.result {
				t.Errorf("Calls() = %+v, want %s", o, tc.result)
			}
		})
	}
}

// Without a file, or with it empty or cut, the observation is void. When the
// callee's SDP is outside the block too, it fails and has both reasons.
func TestCallsMissing(t *testing.T) {
	const uaA, uaB, r, next = "x-1/ua-a/out/pjsua.log", "x-1/ua-b/out/pjsua.log", "record/g2/journal-worker-a-u0.ng.journal", "record/g2/journal-worker-a-u1.ng.journal"
	remove := func(name string) error { return os.Remove(name) }
	empty := func(name string) error { return os.Truncate(name, 0) }
	cutAt := func(s string) func(string) error {
		return func(name string) error {
			b, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			i := bytes.Index(b, []byte(s))
			if i < 0 {
				return fmt.Errorf("no %q in %s", s, name)
			}
			return os.WriteFile(name, b[:i], 0o644)
		}
	}
	noTime := func(name string) error {
		b, err := os.ReadFile(name)
		return errors.Join(err, os.WriteFile(name, append([]byte("no time\n"), b...), 0o644))
	}
	badLine := func(name string) error {
		b, err := os.ReadFile(name)
		return errors.Join(err, os.WriteFile(name, bytes.Replace(b, []byte("12:00:09"), []byte("12:00:08.000 cut\n12:00:09"), 1), 0o644))
	}
	// noEpoch takes the RelayEpoch of the relay of block out of the list.
	noEpoch := func(block string) func(string) error {
		return func(name string) error {
			c := passed()
			b, err := json.Marshal(v1alpha1.RelayEpochList{Items: slices.DeleteFunc(c.epochs, func(re v1alpha1.RelayEpoch) bool { return re.Spec.Block == block })})
			return errors.Join(err, os.WriteFile(name, b, 0o644))
		}
	}
	for _, tc := range []struct {
		name, file string
		damage     func(name string) error
		hides      bool // the callee's SDP or its block
	}{
		{"no x-call-id", "x-call-id", remove, false},
		{"empty x-call-id", "x-call-id", empty, false},
		{"cut x-call-id", "x-call-id", cutAt("1\n"), false},
		{"no r-epoch", "r-epoch", remove, false},
		{"cut r-epoch", "r-epoch", cutAt("0\n"), false},
		{"no inventory", "endpointownerships.json", remove, true},
		{"no RelayEpochs", "record/g2/relayepochs.json", remove, false},
		{"empty RelayEpochs", "record/g2/relayepochs.json", empty, false},
		{"no RelayEpoch of R", "record/g2/relayepochs.json", noEpoch("b0"), false},
		{"no RelayEpoch of the next relay", "record/g2/relayepochs.json", noEpoch("b1"), false},
		{"no journal of R", r, remove, false},
		{"cut journal of R", r, func(name string) error { return os.Truncate(name, journalSize-1) }, false},
		{"no journal of the next relay", next, remove, false},
		{"no log of the caller", uaA, remove, false},
		{"empty log of the caller", uaA, empty, false},
		{"log of the caller cut before the 200", uaA, cutAt("SIP/2.0 200"), false},
		{"log of the caller cut at its end", uaA, cutAt("12:00:09"), false},
		{"log of the caller cut inside a line's prefix", uaA, cutAt(" .PJSUA destroyed"), false},
		{"bad line in the caller's log", uaA, badLine, false},
		{"unreadable log of the caller", uaA, noTime, false},
		{"no log of the callee", uaB, remove, true},
		{"empty log of the callee", uaB, empty, true},
		{"log of the callee cut at its end", uaB, cutAt("12:00:09"), false},
		{"log of the callee cut inside a line's prefix", uaB, cutAt(" .PJSUA destroyed"), false},
		{"log of the callee cut inside a line's time", uaB, cutAt("0:09.000"), false},
		{"unreadable log of the callee", uaB, noTime, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, sent := range []int{1202, 1300} {
				c, dir := passed(), t.TempDir()
				c.sent = sent
				c.write(t, dir)
				if err := tc.damage(filepath.Join(dir, tc.file)); err != nil {
					t.Fatal(err)
				}
				want, voided := "void", false
				if sent == 1300 && !tc.hides {
					want = "fail"
				}
				o := Calls(dir)
				for _, r := range o.Reasons {
					voided = voided || strings.HasPrefix(string(r), "observation-requirement/")
				}
				if string(o.Result) != want || !voided || strings.Contains(fmt.Sprint(o.Reasons), dir) {
					t.Errorf("Calls() with callee port %d = %+v, want %s, with a void reason that has no host path", sent, o, want)
				}
			}
		})
	}
}

// Without the caller's log, what the other files show still fails the call.
func TestCallsNoCaller(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		mod          func(c *labCall)
		noInvite     bool // to the callee
	}{
		{"RelayEpoch of another set", "its RelayEpoch has set 13", func(c *labCall) { c.epochs[1].Spec.SetID = 13 }, false},
		{"two relays answered", "2 relays answered", func(c *labCall) { c.journals[0] = answered("11", "c1") }, false},
		{"no relay took over", "0 relays answered", func(c *labCall) { c.journals[1] = nil }, true},
		{"callee outside every block", "the callee got audio", func(c *labCall) { c.sent = 1300 }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, dir := passed(), t.TempDir()
			tc.mod(&c)
			c.write(t, dir)
			err := os.Remove(filepath.Join(dir, "x-1/ua-a/out/pjsua.log"))
			if tc.noInvite {
				err = errors.Join(err, os.WriteFile(filepath.Join(dir, "x-1/ua-b/out/pjsua.log"), []byte("12:00:09.000  pjsua_core.c  .PJSUA destroyed...\n"), 0o644))
			}
			if err != nil {
				t.Fatal(err)
			}
			if o := Calls(dir); o.Result != "fail" || !strings.Contains(fmt.Sprint(o.Reasons), tc.reason) {
				t.Errorf("Calls() = %+v, want fail for %q", o, tc.reason)
			}
		})
	}
}
