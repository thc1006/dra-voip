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
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Witness answers the witness request of EndpointOwnership name from one
// read of Kamailio, unless its witness has the request's nonce already. It
// counts the dialogs of the record's sets and of unowned sets whose member
// is on the record's IP, and as unattributed those of unowned sets whose
// member has no address, or whose relay is not the one that the executor's
// record has. It writes none while the record is lost or a set has two blocks
// or two members. A refusal records a Warning Event once for each record and
// reason, until the record's witness is written.
func (e *Executor) Witness(ctx context.Context, name string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	err := e.witness(ctx, name)
	r, refused := errors.AsType[*refusal](err)
	if refused {
		err = fmt.Errorf("no witness is written: %w", err)
	}
	switch {
	case err == nil:
		delete(e.refused, name)
	case refused && e.refused[name] != r.reason:
		if werr := e.kube.Warn(ctx, r.reason, err.Error()); werr != nil {
			return errors.Join(err, werr)
		}
		e.refused[name] = r.reason
	}
	return err
}

func (e *Executor) witness(ctx context.Context, name string) error {
	// A ControlTerm's term below the committed one keeps Kamailio closed to
	// new calls, but the witness still answers: it is Kamailio's own state.
	rec, err := e.record(ctx)
	if err != nil {
		return err
	}
	l, err := e.kube.EndpointOwnerships.List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	var eo *v1alpha1.EndpointOwnership
	owner := map[int32]string{}    // the record of each set
	blocks := map[int32][]string{} // the blocks of each set
	for i, o := range l.Items {
		if o.Name == name {
			eo = &l.Items[i]
		}
		for _, b := range o.Spec.Blocks {
			owner[b.KamailioSetID] = o.Name
			blocks[b.KamailioSetID] = append(blocks[b.KamailioSetID], o.Name+"/"+b.Name)
		}
	}
	if eo == nil {
		return fmt.Errorf("no EndpointOwnership %s", name)
	}
	req := eo.Status.WitnessRequest
	if req.Nonce == "" || req.Nonce == eo.Status.Witness.Nonce {
		return nil
	}
	for _, s := range slices.Sorted(maps.Keys(blocks)) {
		if len(blocks[s]) > 1 {
			return &refusal{"SetShared", fmt.Errorf("blocks %s share Kamailio set %d", strings.Join(blocks[s], ", "), s)}
		}
	}
	// Outside read: the first rtpengine RPC after a start or reload waits for each node that does not answer.
	nodes, err := e.show(ctx)
	if err != nil {
		return err
	}
	members := map[int32][]string{}
	for _, n := range nodes {
		members[n.SetID] = append(members[n.SetID], n.URL)
	}
	addrs := map[int32]netip.Addr{} // of each set's member
	for _, s := range slices.Sorted(maps.Keys(members)) {
		if len(members[s]) > 1 {
			return &refusal{"SetMembers", fmt.Errorf("kamailio lists members %s of set %d; the executor removes those "+
				"that its SetAuthority does not name", strings.Join(members[s], ", "), s)}
		}
		_, hostPort, _ := strings.Cut(members[s][0], ":")
		// An IPv4-mapped IPv6 address is the IPv4 one.
		if ap, err := netip.ParseAddrPort(hostPort); err == nil {
			addrs[s] = ap.Addr().Unmap()
		}
	}
	r, err := e.read(ctx, req.SetIDs)
	if err != nil {
		return err
	}
	if err := r.reopenWaiting(); err != nil {
		return err
	}
	w := v1alpha1.Witness{Nonce: req.Nonce, Source: v1alpha1.WitnessSourceKamailio, KamailioToken: r.token,
		ReadTime: r.time.UTC().Format(time.RFC3339Nano), ClosedSetIDs: r.closed, CounterFault: r.fault, Unattributed: r.unattributed}
	ip, _ := netip.ParseAddr(eo.Spec.LocalIP)
	for _, c := range r.counts {
		a, ok := addrs[c.SetID]
		switch o := owner[c.SetID]; {
		case o == name, o == "" && ok && a == ip:
			w.Counts = append(w.Counts, *c)
		// Of a relay that the record does not have, a call may be on the
		// address of a member that the set had before.
		case o == "" && (!ok || relayOf(applied(rec, c.SetID)) != relayOf(v1alpha1.SetAuthoritySpec{ClaimUID: c.ClaimUID, Epoch: c.Epoch})):
			// A live call may count in both.
			w.Unattributed += max(c.Dialogs, c.TerminalOutstanding)
		}
	}
	slices.SortFunc(w.Counts, func(a, b v1alpha1.WitnessCount) int {
		return cmp.Or(cmp.Compare(a.SetID, b.SetID), strings.Compare(a.ClaimUID, b.ClaimUID), strings.Compare(a.Epoch, b.Epoch))
	})
	eo.Status.Witness = w
	_, err = e.kube.EndpointOwnerships.UpdateStatus(ctx, eo)
	return err
}

// reopenWaiting takes each set out of closed while a UA of its ended calls
// may still send media.
func (r *reading) reopenWaiting() error {
	for k := range r.evo {
		t, _ := parseTuple(strings.Split(k, ":"))
		if !slices.Contains(r.closed, t.set) {
			continue
		}
		left, err := r.waitLeft(t)
		if err != nil {
			return err
		}
		if left > 0 {
			r.closed = slices.DeleteFunc(r.closed, func(s int32) bool { return s == t.set })
		}
	}
	return nil
}

// A refusal keeps every witness unwritten until an administrator ends its
// cause; reason names its Warning Event.
type refusal struct {
	reason string
	err    error
}

func (r *refusal) Error() string { return r.err.Error() }

func (r *refusal) Unwrap() error { return r.err }

// A reading is one read of Kamailio for a witness: the token it was read
// under, when it began, the requested sets it closed, whether Kamailio
// failed to count an admission, the dialogs of each tuple, those without
// their tuple, and the tables evo and evt.
type reading struct {
	token        string
	time         time.Time
	closed       []int32
	fault        bool
	counts       map[tuple]*v1alpha1.WitnessCount
	unattributed int64
	evo, evt     map[string]binrpc.Value
}

// read reads Kamailio for a witness of sets between two reads of its
// token, and reads again when the token changed, which only a restart
// does, at most five times. Kamailio without a token is not open yet, and
// gives no reading. A fault closes no set.
func (e *Executor) read(ctx context.Context, sets []int32) (reading, error) {
	// The first read and five more.
	for range 6 {
		t1, ok, err := e.get(ctx, "tok", "token")
		if err != nil {
			return reading{}, err
		}
		if !ok {
			return reading{}, errors.New("kamailio has no token: it is not open yet")
		}
		r := reading{token: t1.Str, time: time.Now()}
		if r.closed, r.fault, err = e.closedSets(ctx, sets); err != nil {
			return reading{}, err
		}
		if r.counts, r.unattributed, err = e.walk(ctx); err != nil {
			return reading{}, err
		}
		if r.evo, r.evt, err = e.outstanding(ctx, r.counts); err != nil {
			return reading{}, err
		}
		// Before the token, so that the flag is of the token's incarnation.
		if v, err := e.shv(ctx, "admfault"); err != nil || v != 0 {
			r.fault = true
		}
		t2, ok, err := e.get(ctx, "tok", "token")
		if err != nil {
			return reading{}, err
		}
		if ok && t2.Str == t1.Str {
			if r.fault {
				r.closed = nil
			}
			return r, nil
		}
	}
	return reading{}, errors.New("kamailio's token changed in each of six reads")
}

// closedSets returns those of sets that are closed: not candidates, with
// an end count equal to the begin count read after it. The route counts a
// begin before it checks that the set is a candidate, so no admission is
// then in flight on such a set and none can pass the check, and one walk
// of the dialogs after this counts the set exactly. A set whose counts
// differ is read again, at most three times. fault says that admfault is
// not 0 or did not read: Kamailio failed to count an admission.
func (e *Executor) closedSets(ctx context.Context, sets []int32) (closed []int32, fault bool, err error) {
	cand, err := e.dump(ctx, "cand")
	if err != nil {
		return nil, false, err
	}
	var open []int32
	for _, s := range sets {
		if !candidate(cand[strconv.Itoa(int(s))]) {
			open = append(open, s)
		}
	}
	for try := 0; ; try++ {
		end, err := e.dump(ctx, "adme")
		if err != nil {
			return nil, false, err
		}
		begin, err := e.dump(ctx, "admb")
		if err != nil {
			return nil, false, err
		}
		if try == 0 {
			v, err := e.shv(ctx, "admfault")
			fault = err != nil || v != 0
		}
		open = slices.DeleteFunc(open, func(s int32) bool {
			// A missing key is the zero Value, the int 0. Equal low 32 bits
			// mean equal counts while admissions in flight and begins that
			// never got an end (each sets admfault) number fewer than 2^32.
			k := strconv.Itoa(int(s))
			if end[k].Kind != binrpc.Int || begin[k].Kind != binrpc.Int || end[k].Int != begin[k].Int {
				return false
			}
			closed = append(closed, s)
			return true
		})
		if len(open) == 0 || try == 3 {
			break
		}
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	slices.Sort(closed)
	return closed, fault, nil
}

// A tuple is the set, claim and epoch of a call.
type tuple struct {
	set          int32
	claim, epoch string
}

// maxDialogs is the most dialogs a Kamailio supports.
const maxDialogs = 12000

// walk counts the dialogs of each tuple in one dlg.list by state:
// accepted in state 1, establishing in 2 and 3, established in 4. A
// dialog in state 5 has ended and counts nowhere, with variables or not.
// bad counts the live dialogs without their tuple.
func (e *Executor) walk(ctx context.Context) (counts map[tuple]*v1alpha1.WitnessCount, bad int64, err error) {
	dialogs, err := e.dialogs(ctx)
	if err != nil {
		return nil, 0, err
	}
	counts = map[tuple]*v1alpha1.WitnessCount{}
	for _, d := range dialogs {
		st := member(d, "state")
		if st.Int == 5 {
			continue
		}
		t, ok := callTuple(d)
		if !ok {
			bad++
			continue
		}
		c := row(counts, t)
		switch st.Int {
		case 1:
			c.Accepted++
		case 2, 3:
			c.Establishing++
		case 4:
			c.Established++
		}
		c.Dialogs++
	}
	return counts, bad, nil
}

// dialogs lists Kamailio's dialogs, each in a state of 1 to 5.
func (e *Executor) dialogs(ctx context.Context) ([]binrpc.Value, error) {
	dialogs, err := e.ctl.Call(ctx, "dlg.list")
	if err == nil && len(dialogs) > maxDialogs {
		err = fmt.Errorf("%d dialogs", len(dialogs))
	}
	// Long dialogs can give a reply too large for the client, and more than
	// 16,384 dialogs a fault of Kamailio's ctl buffer.
	f, _ := errors.AsType[*binrpc.Fault](err)
	if len(dialogs) > maxDialogs || errors.Is(err, binrpc.ErrReplyTooLarge) || f != nil && f.Code == 500 && strings.Contains(f.Message, "buffer too small") {
		return nil, &refusal{"TooManyDialogs", fmt.Errorf("dlg.list: %w, more than the %d dialogs a Kamailio supports", err, maxDialogs)}
	}
	if err != nil {
		return nil, err
	}
	for _, d := range dialogs {
		if st := member(d, "state"); st.Kind != binrpc.Int || st.Int < 1 || st.Int > 5 {
			return nil, fmt.Errorf("dlg.list: a dialog in state %+v", st)
		}
	}
	return dialogs, nil
}

// outstanding adds to counts the calls of each tuple that still owe
// evidence of their end, the live ones included, from htable.dump of evo
// and then of evt, both after the walk. A tuple whose calls owe it gets a
// row even without a live dialog. A malformed evo, or a tuple of evo
// without both times in evt, is a bug that refuses the reading. A bound
// of evo that should hold and does not gives a Warning Event instead. It
// returns evo and evt.
func (e *Executor) outstanding(ctx context.Context, counts map[tuple]*v1alpha1.WitnessCount) (evo, evt map[string]binrpc.Value, err error) {
	if evo, err = e.dump(ctx, "evo"); err != nil {
		return nil, nil, err
	}
	if evt, err = e.dump(ctx, "evt"); err != nil {
		return nil, nil, err
	}
	tuples := map[int32]int{} // by set
	var owed int64
	for k, v := range evo {
		t, ok := parseTuple(strings.Split(k, ":"))
		_, b := evt[k+":b"]
		_, r := evt[k+":r"]
		if !ok || v.Kind != binrpc.Int || v.Int < 0 || !b || !r {
			return nil, nil, &refusal{"EvidenceCounters", fmt.Errorf("evo %s is %+v, evt has b %v and r %v", k, v, b, r)}
		}
		tuples[t.set]++
		owed += int64(v.Int)
		if v.Int == 0 {
			continue
		}
		row(counts, t).TerminalOutstanding = int64(v.Int)
	}
	// A set has at most two tuples, its candidate one and a last one whose
	// calls lack evidence. An alert not recorded holds back nothing.
	for _, s := range slices.Sorted(maps.Keys(tuples)) {
		if tuples[s] > 2 {
			_ = e.kube.Warn(ctx, "EvidenceBound", fmt.Sprintf("evo has %d tuples of set %d, more than two", tuples[s], s))
		}
	}
	if owed > 2*maxDialogs {
		_ = e.kube.Warn(ctx, "EvidenceBound", fmt.Sprintf("%d calls owe evidence of their end, more than twice the %d dialogs a Kamailio supports", owed, maxDialogs))
	}
	return evo, evt, nil
}

// row returns the row of t in counts, which it adds if missing.
func row(counts map[tuple]*v1alpha1.WitnessCount, t tuple) *v1alpha1.WitnessCount {
	if counts[t] == nil {
		counts[t] = &v1alpha1.WitnessCount{SetID: t.set, ClaimUID: t.claim, Epoch: t.epoch}
	}
	return counts[t]
}

// callTuple returns the tuple at the head of dialog d's variable dra,
// set:claim:epoch:time:request, which the route writes before its offer.
func callTuple(d binrpc.Value) (tuple, bool) {
	for _, v := range member(d, "variables").Members {
		dra := member(v, "dra")
		if dra.Kind != binrpc.Str {
			continue
		}
		if f := strings.Split(dra.Str, ":"); len(f) == 5 {
			return parseTuple(f[:3])
		}
		return tuple{}, false
	}
	return tuple{}, false
}

// parseTuple reads a tuple from its fields: a positive set, a claim and an
// epoch of 32 lowercase hex digits.
func parseTuple(f []string) (tuple, bool) {
	if len(f) != 3 || f[1] == "" {
		return tuple{}, false
	}
	set, err := strconv.ParseInt(f[0], 10, 32)
	if _, eerr := ids.ParseEpochID(f[2]); err != nil || set < 1 || eerr != nil {
		return tuple{}, false
	}
	return tuple{int32(set), f[1], f[2]}, true
}

// dump reads table whole, one slot at a time: the value of each key.
func (e *Executor) dump(ctx context.Context, table string) (map[string]binrpc.Value, error) {
	slots, err := e.ctl.Call(ctx, "htable.dump", table)
	if err != nil {
		return nil, err
	}
	keys := map[string]binrpc.Value{}
	for _, s := range slots {
		for _, item := range member(s, "slot").Members {
			name, v := member(item, "name"), member(item, "value")
			if name.Kind != binrpc.Str || v.Name != "value" {
				return nil, fmt.Errorf("htable.dump %s: an item without its name or value: %+v", table, item)
			}
			keys[name.Str] = v
		}
	}
	return keys, nil
}
