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
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// PathCall is the call of the path case: ua-a calls ua-b for 20 s.
var PathCall = g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}

// Path judges a run of the path case from dir, which path.sh filled: the
// inventory, the call that Place left in dir/call, and the RelayEpoch,
// journal and node record of the relay that was drained after the call.
// A file it cannot read makes the error one of the setup.
func Path(dir string) error {
	return failed(Checks(dir))
}

// Stopped judges, by StoppedChecks, a run of the path case whose relay
// the run stopped during the call, as M20's stop-relay does.
func Stopped(dir string) error {
	return failed(StoppedChecks(dir))
}

// Blocked judges, as Path does but for heard, a run of the path case that
// dropped the caller's media during the call, as M20's port-block does.
func Blocked(dir string) error {
	cs, err := Checks(dir)
	return failed(slices.DeleteFunc(cs, func(c Check) bool { return c.Name == "heard" }), err)
}

// Answered judges, as Path does, a run of the path case whose call callee
// answered in ua-b's place, as ua-d does when Kamailio forks X01's call.
func Answered(dir, callee string) error {
	c := PathCall
	c.Callee = callee
	return failed(checks(dir, c, false))
}

func failed(checks []Check, err error) error {
	if err != nil {
		return err
	}
	var errs []error
	for _, c := range checks {
		errs = append(errs, c.Err)
	}
	return errors.Join(errs...)
}

// Check is one check of a path run: its name and why it fails, if it does.
type Check struct {
	Name string
	Err  error
}

// unseenError is why the evidence of a check does not show what it judges.
type unseenError struct{ error }

// Checks are Path's checks of dir, by name: drawn, in-block-ua-a,
// in-block-ua-b, offered, heard and drained. The error is the setup's.
func Checks(dir string) ([]Check, error) {
	return checks(dir, PathCall, false)
}

// StoppedChecks are Stopped's checks of dir: drawn, in-block-ua-a,
// in-block-ua-b, offered without the seal, which only a drain writes, and
// quarantined in place of drained. Heard does not hold after the stop.
func StoppedChecks(dir string) ([]Check, error) {
	return checks(dir, PathCall, true)
}

func checks(dir string, c g0a.Call, stopped bool) ([]Check, error) {
	var eos v1alpha1.EndpointOwnershipList
	var re v1alpha1.RelayEpoch
	var bqs v1alpha1.BlockQuarantineList
	err := errors.Join(ReadJSON(dir, "endpointownerships.json", &eos), ReadJSON(dir, "relayepoch.json", &re),
		ReadJSON(dir, "blockquarantines.json", &bqs))
	if err != nil {
		return nil, fmt.Errorf("setup: %w", err)
	}
	block, err := BlockOf(eos.Items, re)
	node := filepath.Join(dir, "summary", "node-"+re.Spec.Node)
	record, rerr := NodeRecord(node + "-events.jsonl")
	log, lerr := os.ReadFile(node + ".log")
	if rerr = cmp.Or(rerr, lerr); rerr != nil {
		rerr = errors.New(g0a.MaskText(dir, rerr.Error()))
	}
	records, jerr := WholeJournal(filepath.Join(dir, "ng.journal"))
	caller, aerr := os.ReadFile(filepath.Join(dir, "call", c.Caller, "out/pjsua.log"))
	callee, berr := os.ReadFile(filepath.Join(dir, "call", c.Callee, "out/pjsua.log"))
	torn := errors.Is(jerr, journal.ErrTorn)
	if torn {
		jerr = nil
	}
	if err := errors.Join(err, jerr, aerr, berr); err != nil {
		return nil, fmt.Errorf("setup: %w", err)
	}
	sides, aerr, berr := readSides(bytes.NewReader(caller), bytes.NewReader(callee))
	a, b, o := InBlock(c.Caller, sides.Caller, block), InBlock(c.Callee, sides.Callee, block), OfferedUnsealed(records, sides.CallID)
	switch {
	case torn && (o == nil && !stopped || errors.As(o, new(noRecordError))):
		o = unseenError{journal.ErrTorn}
	case !torn && !stopped:
		o = Offered(records, re.Spec.Epoch, sides.CallID)
	}
	if aerr != nil {
		a = aerr
	}
	if berr != nil {
		b = berr
	}
	if sides.CallID == "" {
		o = aerr
	}
	checks := []Check{{"drawn", Drawn(eos.Items)}, {"in-block-" + c.Caller, a}, {"in-block-" + c.Callee, b}, {"offered", o}}
	if stopped {
		return append(checks, Check{"quarantined", Quarantined(re, bqs.Items)}), nil
	}
	// Heard takes only the UAs' tones from the topology.
	return append(checks, Check{"heard", Heard(filepath.Join(dir, "call"), topology.G0a(), c)},
		Check{"drained", drainedBy(log, rerr, re, record, bqs.Items)}), nil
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
