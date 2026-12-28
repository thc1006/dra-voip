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

// Package m04 judges runs of case M04 of docs/cases/g2.md: block 2 is
// added while call A runs through relay-1 on block 1.
package m04

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// CallA is call A, which runs through the addition of block 2.
var CallA = g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 150 * time.Second}

// ErrVoid marks a check that found nothing to judge: the run is void.
var ErrVoid = errors.New("void")

// Tail is how long call A must last after block 2 became Available, for
// the media checks after the step.
const Tail = 15 * time.Second

// WorkerB is the variant that adds block 2 to worker-b's record, which
// relay-2 holds, in variant.txt.
const WorkerB = "worker-b"

// Run is a run of M04 in Dir, as its driver leaves it.
type Run struct {
	Dir       string
	Variant   string                       // variant.txt's; "main" without one
	Purpose   runjson.Purpose              // run.json's; "" without one
	Oracle    bool                         // whether G0's oracle judges the calls
	Inventory []v1alpha1.EndpointOwnership // before the addition
	Relay     v1alpha1.RelayEpoch          // relay-1's, before the addition
	Claim     resourceapi.ResourceClaim    // relay-1's
	Journal   []journal.Record             // relay-1's gate journal
	Cut       error                        // why Journal is not whole
	Events    []events.Event               // of dra-voip-node on relay-1's node
	Add       time.Time                    // when add-block started
	// The relay of the record that gets block 2, before the addition:
	// relay-1, or relay-2 in WorkerB, with its claim, journal and node's
	// events.
	Holder        v1alpha1.RelayEpoch
	HolderClaim   resourceapi.ResourceClaim
	HolderJournal []journal.Record
	HolderCut     error // why HolderJournal, relay-2's, is not whole
	HolderEvents  []events.Event
	EventsErr     error // why a node's events could not be read
}

// Read reads the run in dir. It returns an error when a file that every
// check needs cannot be read.
func Read(dir string) (Run, error) {
	r := Run{Dir: dir}
	var eos v1alpha1.EndpointOwnershipList
	err := errors.Join(r.readPurpose(), g2.ReadJSON(dir, "before/endpointownerships.json", &eos),
		g2.ReadJSON(dir, "before/relayepoch-1.json", &r.Relay), g2.ReadJSON(dir, "before/claim-1.json", &r.Claim))
	r.Inventory = eos.Items
	r.Journal, r.Cut = g2.WholeJournal(filepath.Join(dir, "ng-relay-1.journal"))
	r.Events, r.EventsErr = g2.NodeRecord(filepath.Join(dir, "summary", "node-"+r.Relay.Spec.Node+"-events.jsonl"))
	b, aerr := os.ReadFile(filepath.Join(dir, "add-time.txt"))
	ns, nerr := strconv.ParseInt(string(bytes.TrimSpace(b)), 10, 64)
	r.Add = time.Unix(0, ns).UTC()
	r.Variant = "main"
	if v, verr := os.ReadFile(filepath.Join(dir, "variant.txt")); verr == nil {
		r.Variant = string(bytes.TrimSpace(v))
	}
	if r.Variant != WorkerB {
		r.Holder, r.HolderClaim, r.HolderJournal, r.HolderEvents = r.Relay, r.Claim, r.Journal, r.Events
		return r, errors.Join(err, aerr, nerr)
	}
	// Decoded into zero values: relay-1's share their pointers.
	herr := errors.Join(g2.ReadJSON(dir, "before/relayepoch-2.json", &r.Holder), g2.ReadJSON(dir, "before/claim-2.json", &r.HolderClaim))
	var e2err error
	r.HolderJournal, r.HolderCut = g2.WholeJournal(filepath.Join(dir, "ng-relay-2.journal"))
	r.HolderEvents, e2err = g2.NodeRecord(filepath.Join(dir, "summary", "node-"+r.Holder.Spec.Node+"-events.jsonl"))
	r.EventsErr = errors.Join(r.EventsErr, e2err)
	return r, errors.Join(err, aerr, nerr, herr)
}

// Available returns when the holder's node added block, new, as
// Available at or after the addition started.
func (r Run) Available(block string) (time.Time, bool) {
	for _, e := range r.HolderEvents {
		var d struct{ Block, From, To string }
		if e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil && d.Block == block && d.From == "" && d.To == "Available" &&
			e.Realtime >= r.Add.UnixNano() {
			return time.Unix(0, e.Realtime).UTC(), true
		}
	}
	return time.Time{}, false
}

// eventsLost returns why the holder's node may have written an event after
// the addition started that HolderEvents lack, or nil. After a restart
// kubectl logs prints only the last container's log.
func (r Run) eventsLost() error {
	log, err := os.ReadFile(filepath.Join(r.Dir, "summary", "node-"+r.Holder.Spec.Node+".log"))
	if err := cmp.Or(err, g1.LogCut(log)); err != nil {
		return fmt.Errorf("the log of dra-voip-node on %s: %w", r.Holder.Spec.Node, err)
	}
	if _, lost := g1.Whole(r.HolderEvents); lost != "" {
		return fmt.Errorf("the events of dra-voip-node on %s: %s", r.Holder.Spec.Node, lost)
	}
	if first := time.Unix(0, r.HolderEvents[0].Realtime); first.After(r.Add) {
		return fmt.Errorf("the log of dra-voip-node on %s starts at %s, after the addition", r.Holder.Spec.Node, clock(first))
	}
	return nil
}

// Precondition returns why the precondition does not hold, or nil: Placed,
// Up, and both sides of call A heard each other for its whole time.
func (r Run) Precondition(av time.Time) error {
	return errors.Join(r.Placed(), r.Up(av), r.heardA())
}

func (r Run) heardA() error { return r.hears(filepath.Join(r.Dir, "call-a"), CallA) }

// Placed returns an error unless relay-1 holds block 1, alone in its
// record, and in WorkerB relay-2 its block the same way.
func (r Run) Placed() error {
	err := holds(r.Inventory, r.Relay, r.Claim, "relay-1", "block 1")
	if r.Variant != WorkerB {
		return err
	}
	return errors.Join(err, holds(r.Inventory, r.Holder, r.HolderClaim, "relay-2", "its block"))
}

// holds returns an error unless relay, named name, is Registrable on its
// claim's one device, block, the only block in its record.
func holds(inventory []v1alpha1.EndpointOwnership, relay v1alpha1.RelayEpoch, claim resourceapi.ResourceClaim, name, block string) error {
	b, err := g2.BlockOf(inventory, relay)
	if err != nil {
		return err
	}
	var errs []error
	if p := relay.Status.Node.Phase; p != "Registrable" {
		errs = append(errs, fmt.Errorf("%s's RelayEpoch is %q, want Registrable", name, p))
	}
	if a := claim.Status.Allocation; a == nil || len(a.Devices.Results) != 1 || a.Devices.Results[0].Device != b.Name {
		errs = append(errs, fmt.Errorf("%s's claim does not hold %s's device %s alone", name, block, b.Name))
	}
	for _, eo := range inventory {
		has := slices.ContainsFunc(eo.Spec.Blocks, func(e v1alpha1.BlockEntry) bool { return e.Name == b.Name })
		if n := len(eo.Spec.Blocks); has && n != 1 {
			errs = append(errs, fmt.Errorf("%s has %d blocks before the addition, want %s alone", eo.Name, n, block))
		}
	}
	return errors.Join(errs...)
}

// Up returns an error unless call A went through relay-1, was set up before
// the addition and lasted until Tail after av, with its callee there until
// the end.
func (r Run) Up(av time.Time) error {
	caller, callee, sides, err := r.callA()
	if err != nil {
		return err
	}
	errs := []error{r.through(sides), r.outside(caller, av)}
	_, aerr := g2.SentAt(caller, r.Add, "ACK")
	_, berr := g2.SentAt(caller, r.Add, "BYE")
	// A callee that crashed leaves the caller to hang up a silent call.
	if !g2.HasBYE(callee, r.Add, sides.CallID) {
		berr = errors.Join(berr, fmt.Errorf("%s's log has no BYE of call A", CallA.Callee))
	}
	return errors.Join(append(errs, aerr, berr)...)
}

// through returns an error unless call A, with sides, went through relay-1,
// by its journal, or by A's audio in block 1 if the journal lost its offer.
func (r Run) through(sides g2.Sides) error {
	err := g2.OfferedUnsealed(r.Journal, sides.CallID)
	if err == nil || g2.ReadToEnd(r.Journal, r.Cut) {
		return err
	}
	// Only relay-1 has block 1.
	block, err := g2.BlockOf(r.Inventory, r.Relay)
	if errors.Join(err, g2.InBlock(CallA.Caller, sides.Caller, block), g2.InBlock(CallA.Callee, sides.Callee, block)) != nil {
		return r.Cut
	}
	return nil
}

// outside returns an error if caller, the caller's log of call A, shows that
// it was set up after the addition or ended before Tail after av.
func (r Run) outside(caller []byte, av time.Time) error {
	var errs []error
	ack, err := g2.SentAt(caller, r.Add, "ACK")
	if err == nil && !ack.Before(r.Add) {
		errs = append(errs, fmt.Errorf("call A was set up at %s, not before add-block at %s", clock(ack), clock(r.Add)))
	}
	bye, err := g2.SentAt(caller, r.Add, "BYE")
	switch {
	case err != nil:
	case bye.Before(r.Add):
		errs = append(errs, fmt.Errorf("call A ended at %s, before add-block at %s", clock(bye), clock(r.Add)))
	case bye.Before(av.Add(Tail)):
		errs = append(errs, fmt.Errorf("call A ended at %s, before %s, %v after block 2 became Available", clock(bye), clock(av.Add(Tail)), Tail))
	}
	return errors.Join(errs...)
}

// upUntil returns g2.UpUntil of call A by its caller's log, or a zero time
// unless that shows A set up before the addition and A went through
// relay-1. It returns no later than limit if that is set.
func (r Run) upUntil(limit time.Time) time.Time {
	caller, callee, sides, _ := r.callA()
	through := r.through(sides)
	if block, err := g2.BlockOf(r.Inventory, r.Relay); callee == nil && r.Cut != nil && errors.Is(through, r.Cut) {
		through = errors.Join(err, g2.InBlock(CallA.Caller, sides.Caller, block))
	}
	ack, err := g2.SentAt(caller, r.Add, "ACK")
	if err != nil || !ack.Before(r.Add) || through != nil {
		return time.Time{}
	}
	if t := g2.UpUntil(caller, r.Add, sides.CallID); limit.IsZero() || t.Before(limit) {
		return t
	}
	return limit
}

// mediaUntil returns upUntil, or g2.UpUntil by the callee's log if that is
// earlier: a callee that crashed, or has no log, may have sent no media.
func (r Run) mediaUntil(limit time.Time) time.Time {
	t := r.upUntil(limit)
	_, callee, sides, _ := r.callA()
	if end := g2.UpUntil(callee, r.Add, sides.CallID); end.Before(t) {
		return end
	}
	return t
}

// Carried returns an error unless call A, which went through relay-1, had
// its audio in block 1 and both sides heard each other for as long as they
// recorded, and not themselves. It leaves to Precondition a file that
// cannot be read, a recording under a second or with a faint own tone, and
// a call that ended early or went elsewhere. Of a call that went elsewhere
// it judges only an echo, and so without one side's recording unless the
// call is up, as that side may have stopped.
func (r Run) Carried(up bool) error {
	_, _, sides, err := r.callA()
	block, berr := g2.BlockOf(r.Inventory, r.Relay)
	var errs, unheard []error
	through := errors.Join(err, berr, r.through(sides)) == nil
	if through {
		errs = append(errs, g2.InBlock(CallA.Caller, sides.Caller, block), g2.InBlock(CallA.Callee, sides.Callee, block))
	}
	missing := false
	for _, p := range [][2]string{{CallA.Caller, CallA.Callee}, {CallA.Callee, CallA.Caller}} {
		own, err := topology.G0a().UA(p[0])
		peer, perr := topology.G0a().UA(p[1])
		info, s, rerr := wav.Read(filepath.Join(r.Dir, "call-a", p[0], "out", filepath.Base(g0a.RecFile)))
		// A recording under a second says nothing of what p[0] heard.
		if err := errors.Join(err, perr, rerr, wav.CheckPJMedia(info)); err != nil || len(s) < int(info.SampleRate) {
			missing = true
			continue
		}
		err = g0a.CheckTone(s, tone.Frequencies[peer.Tone], tone.Frequencies[own.Tone], g0a.ToneAmplitude)
		switch {
		case errors.Is(err, g0a.ErrOwnTone):
			errs = append(errs, fmt.Errorf("%s hears itself: %w", p[0], err))
		case err != nil && !errors.Is(err, g0a.ErrFaintOwnTone):
			unheard = append(unheard, fmt.Errorf("%s does not hear %s: %w", p[0], p[1], err))
		}
	}
	if through && (up || !missing) {
		errs = append(errs, unheard...)
	}
	return errors.Join(errs...)
}

// Steady returns g2.SteadyBy of each side of call A that heard the other
// for the whole call, or with a faint own tone, which is no reason for a
// gap. With until it judges what they heard before that. A UA's log
// without the playback start makes it ErrVoid if no gap shows.
func (r Run) Steady(until time.Time) error {
	var gaps, voids []error
	dir, d := filepath.Join(r.Dir, "call-a"), CallA.Duration
	if !until.IsZero() {
		d = 0
	}
	for _, p := range [][2]string{{CallA.Caller, CallA.Callee}, {CallA.Callee, CallA.Caller}} {
		if err := g2.HeardBy(dir, topology.G0a(), p[0], p[1], d); err == nil || errors.Is(err, g0a.ErrFaintOwnTone) {
			if err := g2.SteadyBy(dir, topology.G0a(), p[0], p[1], r.Add, until); errors.Is(err, g2.ErrNoStart) {
				voids = append(voids, void(err))
			} else {
				gaps = append(gaps, err)
			}
		}
	}
	return cmp.Or(errors.Join(gaps...), errors.Join(voids...))
}

// callA returns the caller's and the callee's log of call A, nil for one
// that cannot be read, and what they say of it.
func (r Run) callA() (caller, callee []byte, sides g2.Sides, err error) {
	caller, cerr := os.ReadFile(filepath.Join(r.Dir, "call-a", CallA.Caller, "out", "pjsua.log"))
	callee, eerr := os.ReadFile(filepath.Join(r.Dir, "call-a", CallA.Callee, "out", "pjsua.log"))
	sides, err = g2.ReadSides(bytes.NewReader(caller), bytes.NewReader(callee))
	return caller, callee, sides, cmp.Or(errors.Join(cerr, eerr), err)
}

func clock(t time.Time) string { return t.UTC().Format("15:04:05.000") }
