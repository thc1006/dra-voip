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

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Apply puts the wanted state of set id into Kamailio and acknowledges it
// in the set's SetAuthority. It refuses a state of another term than the
// ControlTerm's and the committed one, of an older revision, or of the
// applied revision with another content. Once it finds the record lost
// while Kamailio's token remains, it applies nothing and keeps Kamailio
// closed to new calls instead.
func (e *Executor) Apply(ctx context.Context, id int32) error {
	r, err := e.Load()
	if errors.Is(err, ErrRecordLost) && e.lost == nil {
		r, err = e.recordLost(ctx, err)
	}
	if e.lost != nil {
		return e.closeAdmission(ctx)
	}
	if err != nil {
		return err
	}
	ct, err := e.kube.ControlTerms.Get(ctx, e.kube.Term)
	if err != nil {
		return err
	}
	sa, err := e.kube.SetAuthorities.Get(ctx, "set-"+strconv.Itoa(int(id)))
	if err != nil {
		return err
	}
	s := sa.Spec
	if s.Term != ct.Spec.Term || s.Term != r.Term {
		return fmt.Errorf("set %d: refused term %d: the ControlTerm has %d, the record %d", id, s.Term, ct.Spec.Term, r.Term)
	}
	// The content is the spec but its revision.
	c := s
	c.Revision = 0
	content, err := json.Marshal(c)
	if err != nil {
		return err
	}
	want := Applied{Term: s.Term, Revision: s.Revision, Content: string(content), Candidate: s.Candidate}
	old := r.Sets[id]
	switch {
	case s.Revision < old.Revision:
		return fmt.Errorf("set %d: refused revision %d, older than the applied %d", id, s.Revision, old.Revision)
	case s.Revision == old.Revision && want.Content != old.Content:
		return fmt.Errorf("set %d: refused revision %d: its content differs from the applied one", id, s.Revision)
	case old == want:
		return e.ack(ctx, sa, r.Incarnation, "Matched")
	}

	want.Pending = true
	if r.Sets == nil {
		r.Sets = map[int32]Applied{}
	}
	r.Sets[id] = want
	if err := e.Save(r); err != nil {
		return err
	}
	if err := e.put(ctx, &r, id, s); err != nil {
		readBack := "Unknown"
		if errors.Is(err, errMismatch) {
			readBack = "Mismatched"
		}
		return errors.Join(fmt.Errorf("set %d: %w", id, err), e.ack(ctx, sa, r.Incarnation, readBack))
	}
	want.Pending = false
	r.Sets[id] = want
	if err := e.Save(r); err != nil {
		return err
	}
	return e.ack(ctx, sa, r.Incarnation, "Matched")
}

var errMismatch = errors.New("read back another value")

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
		if err := e.writeKey(ctx, k[0], k[1]); err != nil {
			return err
		}
	}
	return nil
}

// addCounters creates set id's admission counters at 0 the first time the
// set becomes a candidate in this incarnation of Kamailio, and records
// that; after that only the route changes them.
func (e *Executor) addCounters(ctx context.Context, r *Record, id int32) error {
	if slices.Contains(r.Counted, id) {
		return nil
	}
	for _, table := range []string{"admb", "adme"} {
		if _, err := e.ctl.Call(ctx, "htable.seti", table, strconv.Itoa(int(id)), 0); err != nil {
			return err
		}
	}
	r.Counted = append(r.Counted, id)
	return e.Save(*r)
}

// writeKey sets key of the cand table to value, in one htable.sets, and
// reads it back.
func (e *Executor) writeKey(ctx context.Context, key, value string) error {
	if _, err := e.ctl.Call(ctx, "htable.sets", "cand", key, value); err != nil {
		return err
	}
	v, err := e.ctl.Call(ctx, "htable.get", "cand", key)
	if err != nil {
		return err
	}
	if len(v) != 1 {
		return fmt.Errorf("cand %s: %w: %d values", key, errMismatch, len(v))
	}
	if got := member(member(v[0], "item"), "value"); got.Kind != binrpc.Str || got.Str != value {
		return fmt.Errorf("cand %s: %w %+v, want %q", key, errMismatch, got, value)
	}
	return nil
}

// ack writes the status of sa: its term and revision, Kamailio's
// lifecycle token and the read-back result.
func (e *Executor) ack(ctx context.Context, sa *v1alpha1.SetAuthority, incarnation, readBack string) error {
	sa.Status = v1alpha1.SetAuthorityStatus{Term: sa.Spec.Term, Revision: sa.Spec.Revision, Incarnation: incarnation,
		ReadBack: readBack, Time: time.Now().UTC().Format(time.RFC3339)}
	_, err := e.kube.SetAuthorities.UpdateStatus(ctx, sa)
	return err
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
