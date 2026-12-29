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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// ControlCases are the kind cases that control.sh runs on one cluster, in
// its order. Judge judges a run from control.sh's directory, where a case
// has a directory of its name. A file it cannot read makes the error one
// of the setup.
var ControlCases = []struct {
	Name  string
	Judge func(dir string) error
}{
	{"term-fence", TermFence},
	{"drain-sigterm", DrainSigterm},
	{"end-calls", EndCalls},
	{"kamailio-restart", KamailioRestart},
	{"force-stop", ForceStop},
	{"all-draining", AllDraining},
}

// carrier is a relay as a case of control.sh left it: its RelayEpoch, its
// block, the record of its node and its gate's journal.
type carrier struct {
	epoch   v1alpha1.RelayEpoch
	block   v1alpha1.BlockEntry
	record  []events.Event
	journal []journal.Record
}

// readCarrier reads the relay whose files are in dir's directory name.
func readCarrier(dir, name string) (carrier, error) {
	var c carrier
	var eos v1alpha1.EndpointOwnershipList
	err := errors.Join(ReadJSON(dir, "endpointownerships.json", &eos), ReadJSON(dir, filepath.Join(name, "relayepoch.json"), &c.epoch))
	if err != nil {
		return c, err
	}
	var berr, rerr error
	c.block, berr = BlockOf(eos.Items, c.epoch)
	c.record, rerr = NodeRecord(filepath.Join(dir, "summary", "node-"+c.epoch.Spec.Node+"-events.jsonl"))
	c.journal, err = WholeJournal(filepath.Join(dir, name, "ng.journal"))
	return c, errors.Join(berr, rerr, err)
}

// carried returns the pjsua logs and the Call-ID of the call between
// caller and callee in dir, and an error unless c's relay carried it: its
// journal has the offer, and each side got an SDP in its block.
func (c carrier) carried(dir string, call g0a.Call) (caller, callee []byte, id string, err error) {
	caller, err = os.ReadFile(filepath.Join(dir, call.Caller, "out/pjsua.log"))
	callee, cerr := os.ReadFile(filepath.Join(dir, call.Callee, "out/pjsua.log"))
	if err := errors.Join(err, cerr); err != nil {
		return nil, nil, "", fmt.Errorf("setup: %w", err)
	}
	s, err := ReadSides(bytes.NewReader(caller), bytes.NewReader(callee))
	if err == nil {
		err = errors.Join(InBlock(call.Caller, s.Caller, c.block), InBlock(call.Callee, s.Callee, c.block), OfferedUnsealed(c.journal, s.CallID))
	}
	return caller, callee, s.CallID, err
}

// drained returns an error unless c's relay, whose files are in dir's
// directory name, ended in a planned drain, in order. A relay log that does
// not show its drain complete is an error of the setup.
func (c carrier) drained(dir, name string) error {
	var bqs v1alpha1.BlockQuarantineList
	err := ReadJSON(dir, "blockquarantines.json", &bqs)
	log, lerr := os.ReadFile(filepath.Join(dir, name, "relay.log"))
	watch, werr := os.ReadFile(filepath.Join(dir, "relayepochs-watch.json"))
	if err := errors.Join(err, lerr, werr); err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	seal, err := journal.Sealed(filepath.Join(dir, name, "ng.journal"))
	fail, void := Ordered(c.epoch, seal, log, c.record, watch)
	if void != nil {
		void = fmt.Errorf("setup: %w", void)
	}
	return errors.Join(err, fail, void, Ended(c.epoch, watch), Drained(c.epoch, c.record, bqs.Items))
}

// readTime reads the time in ns that the driver wrote to dir's file name.
func readTime(dir, name string) (time.Time, error) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return time.Time{}, err
	}
	ns, err := strconv.ParseInt(string(bytes.TrimSpace(b)), 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s: %w", name, err)
	}
	return time.Unix(0, ns).UTC(), nil
}

// SigtermCall is the call of drain-sigterm, during which its relay's Pod is
// deleted.
var SigtermCall = g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 60 * time.Second}

// DrainSigterm judges drain-sigterm: the call kept its media through the
// drain that its relay's SIGTERM began, until ua-a hung up, a call placed
// meanwhile went to the other relay, and the relay ended in a planned drain.
func DrainSigterm(dir string) error {
	const name = "drain-sigterm"
	c, err := readCarrier(dir, name)
	other, oerr := readCarrier(dir, name+"/other")
	if err := errors.Join(err, oerr); err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	call := filepath.Join(dir, name, "call")
	caller, _, id, err := c.carried(call, SigtermCall)
	errs := []error{err, Heard(call, topology.G0a(), SigtermCall), c.drained(dir, name)}
	d, ok := wentTo(c.record, c.epoch, "Draining")
	if !ok {
		return errors.Join(append(errs, fmt.Errorf("block %s of epoch %s never went to Draining", c.block.Name, c.epoch.Spec.Epoch))...)
	}
	bye, berr := SentAt(caller, d, "BYE")
	return errors.Join(append(errs, berr, Only(c.journal, id), Steady(call, topology.G0a(), SigtermCall, d),
		placed(filepath.Join(dir, name, "call-b"), d, bye, other.block, other.journal))...)
}

// LongCall is a call that ends only when something else ends it.
var LongCall = g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 5 * time.Minute}

// EndCalls judges end-calls: the call kept its media through its relay's
// drain, until at end-calls.txt dra-voip-plan end-calls was asked to end it; after
// that both sides got a BYE that neither had sent, and the relay ended in
// a planned drain.
func EndCalls(dir string) error {
	const name = "end-calls"
	c, err := readCarrier(dir, name)
	at, terr := readTime(dir, name+"/end-calls.txt")
	if err := errors.Join(err, terr); err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	call := filepath.Join(dir, name, "call")
	caller, callee, _, err := c.carried(call, LongCall)
	errs := []error{err, c.drained(dir, name)}
	if d, ok := wentTo(c.record, c.epoch, "Draining"); !ok || at.Sub(d) < around {
		errs = append(errs, fmt.Errorf("setup: block %s went to Draining at %s, not %v before end-calls at %s", c.block.Name, d.Format(time.TimeOnly), around, at.Format(time.TimeOnly)))
	} else {
		errs = append(errs, steadyUntil(call, topology.G0a(), LongCall, d, at))
	}
	for ua, log := range map[string][]byte{LongCall.Caller: caller, LongCall.Callee: callee} {
		if sent, err := SentAt(log, at, "BYE"); err == nil {
			errs = append(errs, fmt.Errorf("%s sent a BYE at %s", ua, sent.Format(time.TimeOnly)))
		}
		if got, err := GotAt(log, at, "BYE"); err != nil || got.Before(at) {
			errs = append(errs, fmt.Errorf("%s got its BYE at %s, %v, want one after end-calls at %s", ua, got.Format(time.TimeOnly), err, at.Format(time.TimeOnly)))
		}
	}
	return errors.Join(errs...)
}

// ForcedCall is the call of force-stop, up when its relay is stopped.
var ForcedCall = g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 60 * time.Second}

// ForceStop judges force-stop: the relay that drained with its call up had
// its block quarantined for ForcedStop, its container did not end in an
// earlier second, and until then each UA heard the other and none had ended
// the call.
func ForceStop(dir string) error {
	return forcedStop(dir, "force-stop", func(c carrier, q time.Time) (time.Time, error) {
		d, ok := wentTo(c.record, c.epoch, "Draining")
		if !ok || q.Before(d) {
			return time.Time{}, fmt.Errorf("block %s went to Draining at %s and to Quarantined at %s, want both in that order",
				c.block.Name, d.Format(time.TimeOnly), q.Format(time.TimeOnly))
		}
		return d, nil
	})
}

// ForceStopNoExecutor judges force-stop-no-executor as ForceStop, with the
// executor stopped before the drain: until it was forced, the drain waited
// for the executor and the relay did not drain, and when the relay had ended
// its set was still not applied.
func ForceStopNoExecutor(dir string) error {
	const name = "force-stop-no-executor"
	return forcedStop(dir, name, func(c carrier, _ time.Time) (time.Time, error) {
		var waiting v1alpha1.RelayEpoch
		var drains v1alpha1.RelayDrainList
		var sets v1alpha1.SetAuthorityList
		stopped, err := readTime(dir, name+"/executor-stopped.txt")
		err = errors.Join(err, ReadJSON(dir, name+"/relayepoch-waiting.json", &waiting),
			ReadJSON(dir, "relaydrains.json", &drains), ReadJSON(dir, name+"/sets-stopped.json", &sets))
		if err != nil {
			return stopped, fmt.Errorf("setup: %w", err)
		}
		return stopped, errors.Join(notDraining(waiting, c.epoch), waitedForExecutor(drains.Items, c.epoch), notApplied(sets.Items, c.epoch))
	})
}

// notDraining returns an error unless waiting is re before its relay drained.
func notDraining(waiting, re v1alpha1.RelayEpoch) error {
	if waiting.Spec.ClaimUID != re.Spec.ClaimUID || waiting.Spec.Epoch != re.Spec.Epoch {
		return fmt.Errorf("setup: relayepoch-waiting.json is of epoch %q of claim %q, not %q of %q",
			waiting.Spec.Epoch, waiting.Spec.ClaimUID, re.Spec.Epoch, re.Spec.ClaimUID)
	}
	if waiting.Spec.Drain.Requested || waiting.Status.Node.Phase != "Registrable" {
		return fmt.Errorf("epoch %s was %q before the force, its drain requested %v, want Registrable and no drain requested",
			re.Spec.Epoch, waiting.Status.Node.Phase, waiting.Spec.Drain.Requested)
	}
	return nil
}

// waitedForExecutor returns an error unless the drain of re's relay waited
// at least around for the executor to apply the relay's set. The force
// leaves CandidateRemoved as it was and adds Draining.
func waitedForExecutor(drains []v1alpha1.RelayDrain, re v1alpha1.RelayEpoch) error {
	i := slices.IndexFunc(drains, func(d v1alpha1.RelayDrain) bool { return d.Spec.Target.Relay.UID == re.Spec.PodUID })
	if i < 0 {
		return fmt.Errorf("setup: no RelayDrain of Pod UID %q", re.Spec.PodUID)
	}
	removed := meta.FindStatusCondition(drains[i].Status.Conditions, "CandidateRemoved")
	draining := meta.FindStatusCondition(drains[i].Status.Conditions, "Draining")
	if removed == nil || removed.Status != metav1.ConditionFalse || removed.Reason != "NotApplied" {
		return fmt.Errorf("setup: the RelayDrain has CandidateRemoved %+v, want False for NotApplied", removed)
	}
	if draining == nil || draining.LastTransitionTime.Sub(removed.LastTransitionTime.Time) < around {
		return fmt.Errorf("setup: the RelayDrain has CandidateRemoved %+v and Draining %+v, want Draining at least %v later", removed, draining, around)
	}
	return nil
}

// notApplied returns an error unless the drain took the set of re's claim
// out of the candidates and the executor had not applied that.
func notApplied(sets []v1alpha1.SetAuthority, re v1alpha1.RelayEpoch) error {
	i := slices.IndexFunc(sets, func(s v1alpha1.SetAuthority) bool { return s.Spec.ClaimUID == re.Spec.ClaimUID })
	if i < 0 {
		return fmt.Errorf("setup: no set of claim %s in sets-stopped.json", re.Spec.ClaimUID)
	}
	if s := sets[i]; s.Spec.Candidate || !s.Spec.Drained || s.Status.Revision >= s.Spec.Revision {
		return fmt.Errorf("setup: set %d, candidate %v and drained %v, has revision %d of %d applied, want a drained set that is no candidate and an older revision: the executor was not stopped",
			s.Spec.SetID, s.Spec.Candidate, s.Spec.Drained, s.Status.Revision, s.Spec.Revision)
	}
	return nil
}

// forcedStop judges the forced stop of case name at the block's quarantine,
// given to from, the zero time when there was none. from returns the time from
// which the call must be steady, the zero time when it is not known.
func forcedStop(dir, name string, from func(c carrier, q time.Time) (time.Time, error)) error {
	c, err := readCarrier(dir, name)
	var pod corev1.Pod
	var bqs v1alpha1.BlockQuarantineList
	err = errors.Join(err, ReadJSON(dir, name+"/pod.json", &pod), ReadJSON(dir, "blockquarantines.json", &bqs))
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	if string(pod.UID) != c.epoch.Spec.PodUID {
		return fmt.Errorf("setup: pod.json is of Pod UID %q, not the epoch's %q", pod.UID, c.epoch.Spec.PodUID)
	}
	call := filepath.Join(dir, name, "call")
	caller, callee, _, err := c.carried(call, ForcedCall)
	errs := []error{err, quarantinedFor("ForcedStop", c.epoch, bqs.Items)}
	q, ok := wentTo(c.record, c.epoch, "Quarantined")
	d, err := from(c, q)
	if err == nil && !ok {
		err = fmt.Errorf("block %s never went to Quarantined", c.block.Name)
	}
	errs = append(errs, err)
	if !ok {
		return errors.Join(errs...)
	}
	// Kubernetes gives the end in whole seconds.
	if t := relayStatus(pod).State.Terminated; t == nil {
		errs = append(errs, fmt.Errorf("the relay container of %s did not end", pod.Name))
	} else if t.FinishedAt.Time.Before(q.Truncate(time.Second)) {
		errs = append(errs, fmt.Errorf("%s ended at %s, before its block was quarantined at %s", pod.Name, t.FinishedAt.UTC().Format(time.TimeOnly), q.Format(time.TimeOnly)))
	}
	if !d.IsZero() {
		if err := steadyUntil(call, topology.G0a(), ForcedCall, d, q); err != nil {
			errs = append(errs, fmt.Errorf("setup: %w", err))
		}
	}
	for ua, log := range map[string][]byte{ForcedCall.Caller: caller, ForcedCall.Callee: callee} {
		for _, bye := range []func([]byte, time.Time, string) (time.Time, error){SentAt, GotAt} {
			if at, err := bye(log, q, "BYE"); err == nil && at.Before(q) {
				errs = append(errs, fmt.Errorf("setup: %s's call ended at %s, before the forced stop at %s", ua, at.Format(time.TimeOnly), q.Format(time.TimeOnly)))
			}
		}
	}
	return errors.Join(errs...)
}
