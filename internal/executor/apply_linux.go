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

package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Apply puts the wanted state of set id into Kamailio and acknowledges it
// in the set's SetAuthority. A spec of the inventory's fields alone needs
// no term. It refuses a state of another term than the ControlTerm's and
// the committed one, of an older revision, of the applied revision with
// another content, or of a set that Kamailio does not show with the
// spec's member and disabled once it wrote the set database and
// reloaded. Once it finds the record lost while Kamailio's token remains,
// or the ControlTerm behind the committed term, it applies nothing and
// keeps Kamailio closed to new calls instead. A pending set that it refuses
// leaves the candidates.
func (e *Executor) Apply(ctx context.Context, id int32) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	err := e.apply(ctx, id)
	if !errors.Is(err, errRefused) {
		return err
	}
	r, rerr := e.record(ctx)
	if rerr != nil || !r.Sets[id].Pending {
		return errors.Join(err, rerr)
	}
	v, _, gerr := e.get(ctx, "cand", strconv.Itoa(int(id)))
	if gerr != nil || !candidate(v) {
		return errors.Join(err, gerr)
	}
	return errors.Join(err, e.withhold(ctx, &r, id))
}

func (e *Executor) apply(ctx context.Context, id int32) error {
	r, err := e.record(ctx)
	if err != nil {
		return err
	}
	ct, err := e.kube.ControlTerms.Get(ctx, e.kube.Term)
	if err != nil {
		return err
	}
	if err := e.checkTerm(ctx, &r, ct); err != nil {
		return err
	}
	sa, err := e.kube.SetAuthorities.Get(ctx, v1alpha1.SetAuthorityName(id))
	if err != nil {
		return err
	}
	s := sa.Spec
	// The content is the spec but its revision.
	c := s
	c.Revision = 0
	content, err := json.Marshal(c)
	if err != nil {
		return err
	}
	// The revisions of another SetAuthority do not compare with this one's.
	if a, ok := r.Sets[id]; ok && a.UID != "" && a.UID != sa.UID {
		if err := e.forget(ctx, &r, id, false); err != nil {
			return fmt.Errorf("set %d: %w", id, err)
		}
	}
	want := Applied{UID: sa.UID, Term: s.Term, Revision: s.Revision, Content: string(content), Candidate: s.Candidate}
	old := r.Sets[id]
	var prev v1alpha1.SetAuthoritySpec
	_ = json.Unmarshal([]byte(old.Content), &prev)
	want.Unregistered = neverCandidate(sa, r)
	unregistered := want.Unregistered
	if s.Candidate {
		want.Unregistered = false
	}
	switch {
	case s.Revision < old.Revision:
		err := fmt.Errorf("set %d: %w revision %d, older than the applied %d", id, errRefused, s.Revision, old.Revision)
		// Matched would say that Kamailio holds this revision.
		if sa.Status.ReadBack == "Matched" {
			err = errors.Join(err, e.ack(ctx, sa, r, "Mismatched"))
		}
		return err
	case s.Revision == old.Revision && want.Content != old.Content:
		return fmt.Errorf("set %d: %w revision %d: its content differs from the applied one", id, errRefused, s.Revision)
	}
	// No leader has written the set yet, so it is not available. After a
	// recovery the record can still have it as available.
	if inventory(s) && available(r, id, s.Member) {
		if err := e.forget(ctx, &r, id, false); err != nil {
			return fmt.Errorf("set %d: %w", id, err)
		}
	}
	// The member and disabled come from the inventory, so the term does
	// not apply to them.
	if err := e.loadSet(ctx, r, s); err != nil {
		return fmt.Errorf("set %d: %w", id, err)
	}
	// dra-voip-plan waits for this before it adds the set's block.
	if inventory(s) {
		if err := e.setAvailable(ctx, s); err != nil {
			return fmt.Errorf("set %d: %w", id, err)
		}
		return e.ack(ctx, sa, r, "Matched")
	}
	if s.Term != ct.Spec.Term || s.Term != r.Term {
		return fmt.Errorf("set %d: %w term %d: the ControlTerm has %d, the record %d", id, errRefused, s.Term, ct.Spec.Term, r.Term)
	}
	// Kamailio's keys and values separate the fields of a tuple with ':'.
	if strings.Contains(s.ClaimUID, ":") {
		return fmt.Errorf("set %d: %w Claim UID %q", id, errRefused, s.ClaimUID)
	}
	if err := e.setAvailable(ctx, s); err != nil {
		return fmt.Errorf("set %d: %w", id, err)
	}
	if old == want {
		return e.ack(ctx, sa, r, "Matched")
	}

	// After a withdrawal prev is still a candidate and old is not.
	if s.Candidate && (old.Pending || !old.Candidate || prev.ClaimUID != s.ClaimUID || prev.Epoch != s.Epoch) {
		re, err := e.registrable(ctx, s)
		if err == nil {
			err = e.enable(ctx, s, r.Incarnation)
		}
		// Before its first call, so that the token is older than each.
		if err == nil && unregistered {
			err = e.register(ctx, r.Incarnation, re, s, sa.CreationTimestamp)
		}
		// Without a token there is no evidence of its calls' end, so the
		// node quarantines the block of a relay with this mark.
		if err == nil && !re.Status.Kamailio.Registered && !re.Status.Kamailio.Candidate {
			re.Status.Kamailio.Candidate = true
			_, err = e.kube.RelayEpochs.UpdateStatus(ctx, re)
		}
		// Without a token, the status has this revision first, so that no
		// older record on another node takes the relay for one without calls.
		if err == nil && !re.Status.Kamailio.Registered && sa.Status.Revision != s.Revision {
			err = e.ack(ctx, sa, r, "Unknown")
		}
		if err != nil {
			err = fmt.Errorf("set %d: %w candidate: %w", id, errRefused, err)
			// Pending: Kamailio may not hold the withdrawal yet.
			if old.Candidate || old.Pending {
				// Without errRefused, so that Reopen does not open Kamailio.
				if werr := e.withdraw(ctx, &r, id, old, prev); werr != nil {
					return fmt.Errorf("%v; not withdrawn: %w", err, werr)
				}
			}
			return err
		}
	}

	// Mark may not have seen the relay that the set leaves.
	if relayOf(prev) != relayOf(s) {
		r.retire(id)
	}
	want.Pending = true
	if r.Sets == nil {
		r.Sets = map[int32]Applied{}
	}
	r.Sets[id] = want
	if err := e.save(r); err != nil {
		return err
	}
	if err := fault.Point(fault.ExecutorApplyBeforeWrite); err != nil {
		return err
	}
	// Until endc is read back too, the revision stays pending.
	err = e.put(ctx, &r, id, s)
	if err == nil {
		err = e.beginEnd(ctx, &r, s)
	}
	if err != nil {
		readBack := "Unknown"
		if errors.Is(err, errMismatch) {
			readBack = "Mismatched"
		}
		return errors.Join(fmt.Errorf("set %d: %w", id, err), e.ack(ctx, sa, r, readBack))
	}
	want.Pending = false
	r.Sets[id] = want
	if err := e.save(r); err != nil {
		return err
	}
	if err := fault.Point(fault.ExecutorApplyBeforeAck); err != nil {
		return err
	}
	// The first round of an end of calls goes before the acknowledgement.
	if end, ok := r.Ends[id]; ok && end.EndCalls == s.EndCalls && end.Status.Result == "InProgress" && end.Incarnation == r.Incarnation {
		_, err = e.endRound(ctx, &r, id)
	}
	return errors.Join(err, e.ack(ctx, sa, r, "Matched"))
}

// neverCandidate reports whether r shows that the tuple of sa was never a
// candidate. The record knows each candidate of a set that was never
// acknowledged with a term, or not since the record's revision: Kamailio
// may have run on another node, with a record of its own. The revision of
// another SetAuthority does not compare. The relay of any other set can be a
// candidate without a token, and its node then asks for no evidence. So can
// a relay that the record says the set had.
func neverCandidate(sa *v1alpha1.SetAuthority, r Record) bool {
	s := sa.Spec
	a := r.Sets[s.SetID]
	var prev v1alpha1.SetAuthoritySpec
	_ = json.Unmarshal([]byte(a.Content), &prev)
	known := sa.Status.Term == 0 || a.Content != "" && (a.UID == "" || a.UID == sa.UID) && sa.Status.Revision <= a.Revision
	if prev.ClaimUID == s.ClaimUID && prev.Epoch == s.Epoch {
		known = known && a.Unregistered
	} else {
		known = known && !r.had(s.SetID, relayOf(s))
	}
	return s.ClaimUID != "" && known
}

// inventory reports whether s has the inventory's fields alone.
func inventory(s v1alpha1.SetAuthoritySpec) bool {
	return s == v1alpha1.SetAuthoritySpec{SetID: s.SetID, Member: s.Member, Disabled: s.Disabled, Revision: s.Revision}
}

// withdraw takes set id, whose next state was refused, out of the
// candidates at its applied revision, rather than leave its old tuple a
// candidate. The record keeps the content, so that Apply may try the same
// revision again.
func (e *Executor) withdraw(ctx context.Context, r *Record, id int32, old Applied, prev v1alpha1.SetAuthoritySpec) error {
	old.Candidate, old.Pending = false, true
	r.Sets[id] = old
	if err := e.save(*r); err != nil {
		return err
	}
	prev.Candidate, prev.Revision = false, old.Revision
	if err := e.put(ctx, r, id, prev); err != nil {
		return err
	}
	old.Pending = false
	r.Sets[id] = old
	return e.save(*r)
}

// withhold takes set id, which Kamailio may hold as a candidate, out of the
// candidates. It stays pending, so that Apply applies all of its revision.
func (e *Executor) withhold(ctx context.Context, r *Record, id int32) error {
	a, s := r.Sets[id], applied(*r, id)
	s.Candidate, s.Revision = false, a.Revision
	a.Candidate, a.Pending = false, true
	r.Sets[id] = a
	// Saved first, so that Apply checks the relay again if the write fails.
	err := e.save(*r)
	if err == nil {
		err = e.put(ctx, r, id, s)
	}
	if err != nil {
		return fmt.Errorf("set %d: not withdrawn: %w", id, err)
	}
	return nil
}

// registrable returns, from a consistent read, the RelayEpoch of s, one of
// a block its node owns, if it is still Registrable and has no evidence
// request: a candidate written late from an older read must not reopen an
// epoch that is being cleaned.
func (e *Executor) registrable(ctx context.Context, s v1alpha1.SetAuthoritySpec) (*v1alpha1.RelayEpoch, error) {
	l, err := e.kube.RelayEpochs.List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	eos, err := e.kube.EndpointOwnerships.List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var found []v1alpha1.RelayEpoch
	for _, re := range l.Items {
		if re.Spec.SetID == s.SetID && re.Spec.ClaimUID == s.ClaimUID && re.Spec.Epoch == s.Epoch && kube.EpochOwned(eos.Items, &re) == nil {
			found = append(found, re)
		}
	}
	if len(found) != 1 {
		return nil, fmt.Errorf("%d RelayEpochs of Claim UID %q and epoch %q on the node that owns the block", len(found), s.ClaimUID, s.Epoch)
	}
	if n := found[0].Status.Node; n.Phase != "Registrable" || n.EvidenceRequest != "" {
		return nil, fmt.Errorf("RelayEpoch %s is %q with evidence request %q", found[0].Name, n.Phase, n.EvidenceRequest)
	}
	return &found[0], nil
}

// enable enables the member of set s in Kamailio, which pings it first,
// and checks that rtpengine.show lists it active, in no set but the one
// Apply found it in. A member that did not become active, and still is
// not, waits for its next try as in Reenable. A retired set stays disabled,
// and so does a silent relay's member.
func (e *Executor) enable(ctx context.Context, s v1alpha1.SetAuthoritySpec, incarnation string) error {
	if s.Disabled || !s.Available {
		return errors.New("the set is retired or not available")
	}
	if e.relays[s.Member].silent() {
		return fmt.Errorf("%s does not answer", s.Member)
	}
	if time.Now().Before(e.retryOf(s, incarnation).at) {
		if err := e.active(ctx, s); err != nil {
			return fmt.Errorf("not tried again yet: %w", err)
		}
	}
	_, err := e.ctl.Call(ctx, "rtpengine.enable", s.Member, 1)
	e.putOff(s, incarnation)
	if err != nil {
		return err
	}
	if err := e.active(ctx, s); err != nil {
		return err
	}
	delete(e.retries, Row{SetID: s.SetID, URL: s.Member})
	return nil
}

// active checks that rtpengine.show lists the member of s active, in one
// set alone.
func (e *Executor) active(ctx context.Context, s v1alpha1.SetAuthoritySpec) error {
	nodes, err := e.ctl.Call(ctx, "rtpengine.show", s.Member)
	if err == nil && (len(nodes) != 1 || member(nodes[0], "active").Int != 1) {
		err = fmt.Errorf("rtpengine.show %s lists %+v, want it active in set %d alone", s.Member, nodes, s.SetID)
	}
	return err
}

var (
	errMismatch = errors.New("read back another value")
	// errRefused marks a state that Apply refuses to put into Kamailio.
	errRefused = errors.New("refused")
)

// put writes set id's key and the list of candidates, each read back. A
// new candidate gets its key before the list, so that a route that finds
// it in the list finds it a candidate; a set leaves the list before its
// key changes, so that after put only INVITEs that read the list before
// can still pick it.
func (e *Executor) put(ctx context.Context, r *Record, id int32, s v1alpha1.SetAuthoritySpec) error {
	cand := 0
	if s.Candidate {
		cand = 1
		if err := e.addCounters(ctx, r, id); err != nil {
			return err
		}
		if err := e.addEvidence(ctx, s); err != nil {
			return err
		}
	}
	// The list holds only the sets whose keys were read back, and this one.
	var list []string
	for _, i := range slices.Sorted(maps.Keys(r.Sets)) {
		if a := r.Sets[i]; a.Candidate && (!a.Pending || i == id) {
			list = append(list, strconv.Itoa(int(i)))
		}
	}
	keys := [][2]string{{strconv.Itoa(int(id)), fmt.Sprintf("%d:%d:%s:%s", s.Revision, cand, s.ClaimUID, s.Epoch)},
		{"sets", strings.Join(list, ":")}}
	if !s.Candidate {
		slices.Reverse(keys)
	}
	for _, k := range keys {
		if err := e.writeKey(ctx, "cand", k[0], k[1]); err != nil {
			return err
		}
	}
	return nil
}

// candidate reports whether v, a set's key in cand, makes it a candidate, as
// the route reads it: a missing key does not.
func candidate(v binrpc.Value) bool {
	f := strings.Split(v.Str, ":")
	return len(f) > 1 && f[1] == "1"
}

// addCounters creates set id's admission counters at 0 the first time the
// set becomes a candidate in this incarnation of Kamailio, and records
// that; after that only the route changes them. Counters Kamailio already
// has both of count calls admitted before a recovery, so they stay.
func (e *Executor) addCounters(ctx context.Context, r *Record, id int32) error {
	if slices.Contains(r.Counted, id) {
		return nil
	}
	key, found := strconv.Itoa(int(id)), 0
	for _, table := range []string{"admb", "adme"} {
		_, ok, err := e.get(ctx, table, key)
		if err != nil {
			return err
		}
		if ok {
			found++
		}
	}
	// Only a failure between the two writes below leaves one alone. The set
	// joins the list after both, so no call has counted in it.
	if found < 2 {
		for _, table := range []string{"admb", "adme"} {
			if _, err := e.ctl.Call(ctx, "htable.seti", table, key, 0); err != nil {
				return err
			}
		}
	}
	r.Counted = append(r.Counted, id)
	return e.save(*r)
}

// addEvidence creates at 0 the evidence counters of s's tuple that
// Kamailio lacks: its times b and r in evt, then its count in evo, so that
// a reader never finds the count without the times. Those it has count
// calls of the tuple, so they stay; the route never creates them. Before
// the count it removes the set's other tuples that owe none, so that a
// retry after a failed removal removes those still in evo.
func (e *Executor) addEvidence(ctx context.Context, s v1alpha1.SetAuthoritySpec) error {
	t := fmt.Sprintf("%d:%s:%s", s.SetID, s.ClaimUID, s.Epoch)
	for _, k := range [][2]string{{"evt", t + ":b"}, {"evt", t + ":r"}, {"evo", t}} {
		_, ok, err := e.get(ctx, k[0], k[1])
		if err != nil {
			return err
		}
		if ok {
			continue
		}
		if k[0] == "evo" {
			if err := e.dropEvidence(ctx, s.SetID); err != nil {
				return err
			}
		}
		if _, err := e.ctl.Call(ctx, "htable.seti", k[0], k[1], 0); err != nil {
			return err
		}
		v, ok, err := e.get(ctx, k[0], k[1])
		if err != nil {
			return err
		}
		if !ok || v.Kind != binrpc.Int || v.Int != 0 {
			return fmt.Errorf("%s %s: %w %+v, want 0", k[0], k[1], errMismatch, v)
		}
	}
	return nil
}

// dropEvidence removes, for each tuple of set id that owes no evidence, the
// mark of an end of calls and then the evidence counters, the count first,
// as addEvidence creates it last.
// It relies on a set taking its next relay only once the set was closed for
// the last one and that one's count was 0.
func (e *Executor) dropEvidence(ctx context.Context, id int32) error {
	evo, err := e.dump(ctx, "evo")
	if err != nil {
		return err
	}
	for _, old := range slices.Sorted(maps.Keys(evo)) {
		v := evo[old]
		if !strings.HasPrefix(old, fmt.Sprintf("%d:", id)) || v.Kind != binrpc.Int || v.Int != 0 {
			continue
		}
		for _, k := range [][2]string{{"endc", old}, {"evo", old}, {"evt", old + ":b"}, {"evt", old + ":r"}} {
			if _, err := e.ctl.Call(ctx, "htable.delete", k[0], k[1]); unless(err, 404) != nil {
				return err
			}
		}
	}
	return nil
}

// writeKey sets key of table to value, in one htable.sets, and reads it
// back.
func (e *Executor) writeKey(ctx context.Context, table, key, value string) error {
	if _, err := e.ctl.Call(ctx, "htable.sets", table, key, value); err != nil {
		return err
	}
	v, ok, err := e.get(ctx, table, key)
	if err != nil {
		return err
	}
	if !ok || v.Kind != binrpc.Str || v.Str != value {
		return fmt.Errorf("%s %s: %w %+v, want %q", table, key, errMismatch, v, value)
	}
	return nil
}

// get reads key of table: its value, or false when the table has no such
// key.
func (e *Executor) get(ctx context.Context, table, key string) (binrpc.Value, bool, error) {
	v, err := e.ctl.Call(ctx, "htable.get", table, key)
	if f, ok := errors.AsType[*binrpc.Fault](err); ok && f.Code == 500 && f.Message == noKey {
		return binrpc.Value{}, false, nil
	}
	if err != nil {
		return binrpc.Value{}, false, err
	}
	if len(v) != 1 {
		return binrpc.Value{}, false, fmt.Errorf("%s %s: %w: %d values", table, key, errMismatch, len(v))
	}
	return member(member(v[0], "item"), "value"), true, nil
}

// ack writes the status of sa: its term and revision, Kamailio's
// lifecycle token, the read-back result and r's end of calls of the set.
func (e *Executor) ack(ctx context.Context, sa *v1alpha1.SetAuthority, r Record, readBack string) error {
	sa.Status = v1alpha1.SetAuthorityStatus{Term: sa.Spec.Term, Revision: sa.Spec.Revision, Incarnation: r.Incarnation,
		ReadBack: readBack, Time: time.Now().UTC().Format(time.RFC3339), EndCalls: r.Ends[sa.Spec.SetID].Status}
	got, err := e.kube.SetAuthorities.UpdateStatus(ctx, sa)
	if err != nil {
		return err
	}
	// A later acknowledgement needs its resource version.
	*sa = *got
	return nil
}

// member returns the member name of struct v, or a zero Value.
func member(v binrpc.Value, name string) binrpc.Value {
	for _, m := range v.Members {
		if m.Name == name {
			return m
		}
	}
	return binrpc.Value{}
}
