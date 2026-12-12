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
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// A reading is one read of Kamailio for a witness: the token it was read
// under, when it began, the requested sets it closed, whether Kamailio
// failed to count an admission, the dialogs of each tuple, and those
// without their tuple.
type reading struct {
	token        string
	time         time.Time
	closed       []int32
	fault        bool
	counts       map[tuple]*v1alpha1.WitnessCount
	unattributed int64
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
		if err := e.outstanding(ctx, r.counts); err != nil {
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
		// As the route reads it: a missing key is no candidate either.
		if f := strings.Split(cand[strconv.Itoa(int(s))].Str, ":"); len(f) < 2 || f[1] != "1" {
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
			// A key not in the table is the zero Value, the int 0. The
			// counts are the low 32 bits of Kamailio's, which are equal
			// only if the full counts are while fewer than 2^32
			// admissions are in flight.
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

// walk counts the dialogs of each tuple in one dlg.list by state:
// accepted in state 1, establishing in 2 and 3, established in 4. A
// dialog in state 5 has ended and counts nowhere, with variables or not.
// bad counts the live dialogs without their tuple.
func (e *Executor) walk(ctx context.Context) (counts map[tuple]*v1alpha1.WitnessCount, bad int64, err error) {
	dialogs, err := e.ctl.Call(ctx, "dlg.list")
	if err != nil {
		return nil, 0, err
	}
	counts = map[tuple]*v1alpha1.WitnessCount{}
	for _, d := range dialogs {
		st := member(d, "state")
		if st.Kind != binrpc.Int || st.Int < 1 || st.Int > 5 {
			return nil, 0, fmt.Errorf("dlg.list: a dialog in state %+v", st)
		}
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

// outstanding adds to counts the calls of each tuple that still owe
// evidence of their end, the live ones included, from htable.dump of evo
// and then of evt, both after the walk. A tuple whose calls owe it gets a
// row even without a live dialog. A malformed evo, or a tuple of evo
// without both times in evt, is a bug: it gives no reading, but a Warning
// Event.
func (e *Executor) outstanding(ctx context.Context, counts map[tuple]*v1alpha1.WitnessCount) error {
	evo, err := e.dump(ctx, "evo")
	if err != nil {
		return err
	}
	evt, err := e.dump(ctx, "evt")
	if err != nil {
		return err
	}
	for k, v := range evo {
		t, ok := parseTuple(strings.Split(k, ":"))
		_, b := evt[k+":b"]
		_, r := evt[k+":r"]
		if !ok || v.Kind != binrpc.Int || v.Int < 0 || !b || !r {
			err := fmt.Errorf("evo %s is %+v, evt has b %v and r %v", k, v, b, r)
			return errors.Join(err, e.kube.Warn(ctx, "EvidenceCounters", "no witness is written: "+err.Error()))
		}
		if v.Int == 0 {
			continue
		}
		row(counts, t).TerminalOutstanding = int64(v.Int)
	}
	return nil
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
