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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/pjlog"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// placing is what a run shows of where its calls X went.
type placing struct {
	blocks []v1alpha1.BlockEntry // of the inventory
	relays []served
	whole  bool   // relays has every relay, each with its whole journal
	epoch  string // R's
	hit    string // the call whose offer R's fault was to hit
}

// heard is the SDP that one side of a call got.
type heard struct {
	side string
	sdp  sipmsg.SDP
	cut  bool // its log is cut, missing or does not parse
}

// Calls judges gatefault-calls, for each call X of the lab run in dir: a
// relay got the offer for its own set and answered it ok, and both sides
// got SDP in its block. The offer that R's fault hit needs only the request
// at R. That R may answer it ok, as in M11, is for the case's judge to say.
// A call that a run of g0run gave up has its logs in out-N, not in out.
func Calls(dir string) g1.Observation {
	var p placing
	var fails, voids []string
	void := func(err error) {
		if err != nil {
			voids = append(voids, g0a.MaskText(dir, err.Error()))
		}
	}
	var errs [3]error
	p.relays, p.blocks, errs[0] = readServed(dir)
	p.whole = errs[0] == nil
	p.epoch, errs[1] = readWholeLine(filepath.Join(dir, "r-epoch"))
	p.hit, errs[2] = readWholeLine(filepath.Join(dir, "x-call-id"))
	void(errors.Join(errs[:]...))
	if !slices.ContainsFunc(p.relays, func(s served) bool { return s.epoch.Epoch == p.epoch }) {
		void(errors.New("record/g2 has no RelayEpoch and journal of R's epoch " + p.epoch))
	}
	seen := map[string]bool{}
	outs, _ := filepath.Glob(filepath.Join(dir, "x-*", g2.PathCall.Caller, "out*"))
	for _, out := range outs {
		x := filepath.Dir(filepath.Dir(out))
		caller, callerCut := readUALog(filepath.Join(out, "pjsua.log"))
		callee, calleeCut := readUALog(filepath.Join(x, g2.PathCall.Callee, filepath.Base(out), "pjsua.log"))
		void(errors.Join(callerCut, calleeCut))
		sides, err := g2.ReadSides(bytes.NewReader(caller), bytes.NewReader(callee))
		if sides.CallID == "" {
			void(fmt.Errorf("%s: %w", out, err))
			continue
		}
		seen[sides.CallID] = true
		if err != nil && callerCut == nil && calleeCut == nil {
			fails = append(fails, fmt.Sprintf("call %s: %v", sides.CallID, err))
		}
		fails = append(fails, p.misplaced(sides.CallID,
			heard{"the caller", sides.Caller, callerCut != nil}, heard{"the callee", sides.Callee, calleeCut != nil})...)
	}
	for _, s := range p.relays {
		for _, r := range s.journal {
			if r.Kind == journal.Request && !seen[r.CallID] {
				seen[r.CallID] = true
				void(fmt.Errorf("no UA log has call %s, which the journal of %s has", r.CallID, s.block.Name))
				fails = append(fails, p.misplaced(r.CallID)...)
			}
		}
	}
	if p.hit != "" && !seen[p.hit] {
		void(fmt.Errorf("no UA log has call %s of x-call-id", p.hit))
	}
	return g1.NewObservation("gatefault-calls", fails, voids)
}

// misplaced returns why call, of which sides heard, was not placed as Calls
// wants.
func (p placing) misplaced(call string, sides ...heard) (fails []string) {
	failf := func(format string, args ...any) {
		fails = append(fails, fmt.Sprintf("call %s: ", call)+fmt.Sprintf(format, args...))
	}
	// A log that is cut may lack its SDP.
	sides = slices.DeleteFunc(sides, func(h heard) bool { return h.cut && h.sdp.Audio == nil })
	answered := 0
	for _, s := range p.relays {
		faulted := s.epoch.Epoch == p.epoch && call == p.hit
		// Without r-epoch or x-call-id it may be.
		open := (p.epoch == "" || s.epoch.Epoch == p.epoch) && (p.hit == "" || call == p.hit)
		i := slices.IndexFunc(s.journal, func(r journal.Record) bool { return r.Kind == journal.Request && r.CallID == call })
		if i < 0 {
			if faulted && s.whole {
				failf("R's journal has no request of it")
			}
			continue
		}
		// g2.cfg ends an offer's request ID in the set it picked and "-o".
		if id, set := s.journal[i].ID, s.block.KamailioSetID; s.epoch.SetID != set || !strings.HasSuffix(id, fmt.Sprintf("-%d-o", set)) {
			failf("the relay of %s, set %d, got request %s, and its RelayEpoch has set %d", s.block.Name, set, id, s.epoch.SetID)
		}
		if err := g2.OfferedUnsealed(s.journal, call); err != nil {
			if !open && s.whole {
				failf("%s: %v", s.block.Name, err)
			}
			continue
		}
		answered++
		for _, h := range sides {
			if err := g2.InBlock(h.side, h.sdp, s.block); err != nil {
				failf("%v", err)
			}
		}
	}
	// Whichever relay took the call, its SDP is in a block of the inventory.
	for _, h := range sides {
		if answered == 0 && len(p.blocks) > 0 && !slices.ContainsFunc(p.blocks, func(b v1alpha1.BlockEntry) bool { return g2.InBlock(h.side, h.sdp, b) == nil }) {
			failf("the SDP of %s is in no block of the inventory", h.side)
		}
	}
	if answered > 1 || answered == 0 && p.whole {
		failf("%d relays answered its offer ok, want 1", answered)
	}
	return fails
}

// unknownX voids what needs X's Call-ID when x-call-id is not read whole. The
// judge returns why beside its rows.
const unknownX = "x-call-id does not name call X"

// unknownBlock voids what needs R's block, as unknownX does for X.
const unknownBlock = "r-block does not name R's block"

// unknownNode voids what needs R's node.
const unknownNode = "neither relay-pod.json nor r-claim.json names R's node"

// readWholeLine is ReadLine of a file whose line must end.
func readWholeLine(file string) (string, error) {
	b, err := os.ReadFile(file)
	if err == nil && !bytes.HasSuffix(b, []byte("\n")) {
		err = fmt.Errorf("%s is cut: its line does not end", file)
	}
	if err != nil {
		return "", err
	}
	return ReadLine(file)
}

// readUALog reads a pjsua.log, with an error when pjsua did not end it or
// it does not parse.
func readUALog(file string) ([]byte, error) {
	b, err := os.ReadFile(file)
	if err == nil && !bytes.HasSuffix(b, []byte("PJSUA destroyed...\n")) {
		err = fmt.Errorf("%s is cut: it does not end with PJSUA destroyed", file)
	}
	if err == nil {
		if _, perr := pjlog.Parse(bytes.NewReader(b), time.Now()); perr != nil {
			err = fmt.Errorf("%s: %w", file, perr)
		}
	}
	return b, err
}
