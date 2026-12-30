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
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// PathCall is the call of the path case: ua-a calls ua-b for 20 s.
var PathCall = g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}

// Path judges a run of the path case from dir, which path.sh filled: the
// inventory, the call that Place left in dir/call, and the RelayEpoch,
// journal and node record of the relay that was drained after the call.
// It returns why the run fails and what its evidence does not show.
func Path(dir string) (fail, void error) {
	return failed(Checks(dir))
}

// Stopped judges, by StoppedChecks, a run of the path case whose relay
// the run stopped during the call, as M20's stop-relay does.
func Stopped(dir string) (fail, void error) {
	return failed(StoppedChecks(dir))
}

// Blocked judges, as Path does but for heard, a run of the path case that
// dropped the caller's media during the call, as M20's port-block does.
func Blocked(dir string) (fail, void error) {
	return failed(slices.DeleteFunc(Checks(dir), func(c Check) bool { return c.Name == "heard" }))
}

// Demo judges, as Path does but for drawn, a run of hack/demo/demo.sh, which
// gives each worker one block, by default the fixed inventory's.
func Demo(dir string) (fail, void error) {
	return failed(slices.DeleteFunc(Checks(dir), func(c Check) bool { return c.Name == "drawn" }))
}

// Answered judges, as Path does, a run of the path case whose call callee
// answered in ua-b's place, as ua-d does when Kamailio forks X01's call.
func Answered(dir, callee string) (fail, void error) {
	c := PathCall
	c.Callee = callee
	return failed(checks(dir, c, false))
}

func failed(checks []Check) (fail, void error) {
	for _, c := range checks {
		fail, void = errors.Join(fail, c.Err), errors.Join(void, c.Void)
	}
	return fail, void
}

// Check is one check of a path run: its name, why it fails, if it does,
// and why its evidence does not show all that it judges, if so.
type Check struct {
	Name      string
	Err, Void error
}

// unseenError is why the evidence of a check does not show what it judges.
type unseenError struct{ error }

// unseenFile is err of reading a file of the run in dir as an unseenError
// without the run's path, or nil.
func unseenFile(dir string, err error) error {
	if err == nil {
		return nil
	}
	return unseenError{errors.New(g0a.MaskText(dir, err.Error()))}
}

// checkOf is the check name, which each unseenError of errs voids and each
// other error fails.
func checkOf(name string, errs ...error) Check {
	c := Check{Name: name}
	for _, err := range errs {
		if _, ok := errors.AsType[unseenError](err); ok {
			c.Void = errors.Join(c.Void, err)
		} else {
			c.Err = errors.Join(c.Err, err)
		}
	}
	return c
}

// Checks are Path's checks of dir, by name: drawn, in-block-ua-a,
// in-block-ua-b, offered, heard and drained. A file that cannot be read
// voids only the checks that read it.
func Checks(dir string) []Check {
	return checks(dir, PathCall, false)
}

// StoppedChecks are Stopped's checks of dir: drawn, in-block-ua-a,
// in-block-ua-b, offered without the seal, which only a drain writes, and
// quarantined in place of drained. Heard does not hold after the stop.
func StoppedChecks(dir string) []Check {
	return checks(dir, PathCall, true)
}

func checks(dir string, c g0a.Call, stopped bool) []Check {
	var eos v1alpha1.EndpointOwnershipList
	noEOs := unseenFile(dir, ReadJSON(dir, "endpointownerships.json", &eos))
	re, noEpoch := readEpoch(dir)
	bqs, err := ReadQuarantines(dir)
	noBQs := unseenFile(dir, err)
	caller, aerr := os.ReadFile(filepath.Join(dir, "call", c.Caller, "out/pjsua.log"))
	callee, berr := os.ReadFile(filepath.Join(dir, "call", c.Callee, "out/pjsua.log"))
	sides, noCaller, noCallee := readSides(bytes.NewReader(caller), bytes.NewReader(callee))
	noCaller, noCallee = cmp.Or(unseenFile(dir, aerr), noCaller), cmp.Or(unseenFile(dir, berr), noCallee)

	drawn := noEOs
	if drawn == nil {
		drawn = Drawn(eos.Items)
	}
	noName := cmp.Or(noEpoch, unset("spec.block", re.Spec.Block))
	block, noBlock := v1alpha1.BlockEntry{}, errors.Join(noEOs, noName)
	if noBlock == nil {
		block, noBlock = BlockOf(eos.Items, re)
	}
	inBlock := func(ua string, sdp sipmsg.SDP, got bool, noSDP error) Check {
		var err error
		// An SDP without audio is in no block.
		if got && (noBlock == nil || sdp.Audio == nil) {
			err = InBlock(ua, sdp, block)
		}
		return checkOf("in-block-"+ua, noSDP, noBlock, err)
	}
	records, jerr := WholeJournal(filepath.Join(dir, "ng.journal"))
	cut := unseenFile(dir, jerr)
	// A planned end needs the seal, and the drivers copy the journal after
	// they read the end: the record is torn on the node too.
	if errors.Is(jerr, journal.ErrTorn) && re.Status.Node.EndReason == "PlannedEnd" {
		cut = jerr
	}
	offer := offerErrs(records, cut, re.Spec.Epoch, sides.CallID, stopped)
	if sides.CallID == "" {
		offer = append(offer, noCaller)
	}
	if !stopped {
		offer = append(offer, noEpoch)
	}
	checks := []Check{checkOf("drawn", drawn), inBlock(c.Caller, sides.Caller, sides.gotCaller, noCaller),
		inBlock(c.Callee, sides.Callee, sides.gotCallee, noCallee),
		checkOf("offered", offer...)}
	noName = cmp.Or(noName, unset("spec.node", re.Spec.Node))
	if stopped {
		var err error
		// The relay's end shows without its names and the BlockQuarantines.
		if noEpoch == nil && (noName == nil && noBQs == nil || re.Status.Node.EndReason != "UnplannedEnd") {
			err = Quarantined(re, bqs)
		}
		return append(checks, checkOf("quarantined", noName, noBQs, err))
	}
	drained := []error{noName, noBQs}
	if noName == nil {
		node := filepath.Join(dir, "summary", "node-"+re.Spec.Node)
		record, err := NodeRecord(node + "-events.jsonl")
		log, lerr := os.ReadFile(node + ".log")
		drained = append(drained, drainedBy(log, unseenFile(dir, cmp.Or(err, lerr)), re, record, bqs))
	} else if noEpoch == nil || re.Status.Node.EndReason != "" {
		// The relay's end shows without its names, and a quarantine without the epoch.
		wrong, _ := drain(re, nil, bqs)
		drained = append(drained, wrong...)
	} else if re.Spec.Block != "" {
		drained = append(drained, quarantinesOf(re.Spec.Block, bqs)...)
	}
	// Heard takes only the UAs' tones from the topology.
	return append(checks, checkOf("heard", Heard(filepath.Join(dir, "call"), topology.G0a(), c)), checkOf("drained", drained...))
}

// readEpoch reads the RelayEpoch of the run in dir. One without its epoch
// is an unseenError, as one that cannot be read is.
func readEpoch(dir string) (v1alpha1.RelayEpoch, error) {
	var re v1alpha1.RelayEpoch
	err := ReadJSON(dir, "relayepoch.json", &re)
	if err == nil && re.Spec.Epoch == "" {
		err = errors.New("relayepoch.json has no spec.epoch")
	}
	return re, unseenFile(dir, err)
}

// unset is an unseenError if v, the value of field in relayepoch.json, is "".
func unset(field, v string) error {
	if v != "" {
		return nil
	}
	return unseenError{fmt.Errorf("relayepoch.json has no %s", field)}
}

// ReadQuarantines reads the BlockQuarantines of the run in dir.
func ReadQuarantines(dir string) ([]v1alpha1.BlockQuarantine, error) {
	return ReadQuarantineList(dir, "blockquarantines.json")
}

// ReadQuarantineList reads the list of BlockQuarantines that kubectl left in
// dir's file name. One without items or a list's kind, which kubectl never
// prints, is an error, beside the items it has.
func ReadQuarantineList(dir, name string) ([]v1alpha1.BlockQuarantine, error) {
	var l v1alpha1.BlockQuarantineList
	err := ReadJSON(dir, name, &l)
	switch {
	case err != nil:
		return nil, err
	case l.Items == nil:
		return nil, fmt.Errorf("%s has no items", name)
	case !strings.HasSuffix(l.Kind, "List"):
		return l.Items, fmt.Errorf("%s has the kind %q, not a list's", name, l.Kind)
	}
	return l.Items, nil
}

// ReadJSON decodes dir's file name into v.
func ReadJSON(dir, name string, v any) error {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// ReadWindowEnd returns the end that a driver wrote to dir's window.json, by
// the node's clock. A file without one is an error.
func ReadWindowEnd(dir string) (time.Time, error) {
	var window struct{ End int64 }
	if err := ReadJSON(dir, "window.json", &window); err != nil {
		return time.Time{}, err
	}
	if window.End == 0 {
		return time.Time{}, errors.New("window.json has no end")
	}
	return time.Unix(0, window.End), nil
}

// BlockOf returns the block of re's relay from the inventory.
func BlockOf(eos []v1alpha1.EndpointOwnership, re v1alpha1.RelayEpoch) (v1alpha1.BlockEntry, error) {
	for _, eo := range eos {
		for _, b := range eo.Spec.Blocks {
			if b.Name == re.Spec.Block {
				return b, nil
			}
		}
	}
	return v1alpha1.BlockEntry{}, fmt.Errorf("no EndpointOwnership has block %q of RelayEpoch %s", re.Spec.Block, re.Name)
}

// NodeRecord reads the events of a dra-voip-node from file, one a line. With
// an error it returns the events of the lines that parse.
func NodeRecord(file string) ([]events.Event, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var out []events.Event
	var bad error
	for line := range bytes.Lines(b) {
		var e events.Event
		if err := json.Unmarshal(line, &e); err != nil {
			bad = cmp.Or(bad, fmt.Errorf("%s: %w", file, err))
			continue
		}
		out = append(out, e)
	}
	return out, bad
}
