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
	"slices"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// loadSet makes Kamailio of incarnation r.Incarnation hold set s.SetID:
// its member alone, disabled for good when s retires the set; the
// availability waits for the term check. When Kamailio does not hold the
// set, it writes the row of each SetAuthority that the set database
// lacks, or holds enabled while the spec disables it, and reloads, so
// that a reload never drops a set the database lost. Without a write it
// reloads at most once in an incarnation, as for a Kamailio that started
// before its database. After a reload it disables again the member of
// each set that the record does not make available. A disabled row is
// never enabled again: the inventory only retires a set.
func (e *Executor) loadSet(ctx context.Context, r Record, s v1alpha1.SetAuthoritySpec) error {
	notShown := e.shown(ctx, s)
	if !errors.Is(notShown, errRefused) {
		return notShown
	}
	rows, err := e.db.Rows(ctx)
	if err != nil {
		return err
	}
	// The keys have Disabled false.
	disabled := map[Row]bool{}
	for _, row := range rows {
		disabled[Row{SetID: row.SetID, URL: row.URL}] = row.Disabled
	}
	l, err := e.kube.SetAuthorities.List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	written := false
	for _, sa := range l.Items {
		row := Row{SetID: sa.Spec.SetID, URL: sa.Spec.Member}
		if d, ok := disabled[row]; ok && (d || !sa.Spec.Disabled) {
			continue
		}
		e.loaded, written = "", true
		row.Disabled = sa.Spec.Disabled
		if err := e.db.Put(ctx, row); err != nil {
			return err
		}
	}
	if !written && e.loaded == r.Incarnation {
		return notShown
	}
	if _, err := e.ctl.Call(ctx, "rtpengine.reload"); err != nil {
		return err
	}
	e.loaded = r.Incarnation
	// The record, not the API, says which sets are available: a spec
	// may be an older leader's.
	members := map[string]int{}
	for _, sa := range l.Items {
		members[sa.Spec.Member]++
	}
	var errs []error
	for _, sa := range l.Items {
		switch {
		case available(r, sa.Spec.SetID):
		case members[sa.Spec.Member] > 1:
			errs = append(errs, fmt.Errorf("member %s of set %d is in another set too", sa.Spec.Member, sa.Spec.SetID))
		default:
			_, err := e.ctl.Call(ctx, "rtpengine.enable", sa.Spec.Member, 0)
			errs = append(errs, err)
		}
	}
	return errors.Join(append(errs, e.shown(ctx, s))...)
}

// available reports whether the state the executor applied to set id, at
// a term it was fenced to, makes the set's member available.
func available(r Record, id int32) bool {
	var s v1alpha1.SetAuthoritySpec
	_ = json.Unmarshal([]byte(r.Sets[id].Content), &s)
	return s.Available
}

// setAvailable disables the member of set s for good unless s makes it
// available, and enables it otherwise. rtpengine.enable changes every node
// of the URL, so a URL that another set lists is an error, and the member
// of a set whose row the database disables is never enabled.
func (e *Executor) setAvailable(ctx context.Context, s v1alpha1.SetAuthoritySpec) error {
	off := s.Disabled || !s.Available
	// state returns whether Kamailio disables the member, and the other
	// sets that list it.
	state := func() (bool, []int32, error) {
		rows, err := e.show(ctx)
		var mine bool
		var others []int32
		for _, r := range rows {
			switch {
			case r.URL != s.Member:
			case r.SetID == s.SetID:
				mine = r.Disabled
			default:
				others = append(others, r.SetID)
			}
		}
		return mine, others, err
	}
	d, others, err := state()
	if err != nil || d == off {
		return err
	}
	if len(others) > 0 {
		return fmt.Errorf("member %s is in sets %v too", s.Member, others)
	}
	enable := 0
	if !off {
		enable = 1
		rows, err := e.db.Rows(ctx)
		if err != nil {
			return err
		}
		if slices.Contains(rows, Row{SetID: s.SetID, URL: s.Member, Disabled: true}) {
			return fmt.Errorf("%w: the set database disables the set for good", errRefused)
		}
	}
	if _, err := e.ctl.Call(ctx, "rtpengine.enable", s.Member, enable); err != nil {
		return err
	}
	if d, _, err = state(); err != nil || d == off {
		return err
	}
	return fmt.Errorf("%w: the member is disabled %t after rtpengine.enable %d", errRefused, d, enable)
}

// node is a node that rtpengine.show all lists: its row, and whether
// Kamailio sends it commands, which it does not while it disables the
// node for good or for a while.
type node struct {
	Row
	Active bool
}

// show returns every node that rtpengine.show all lists.
func (e *Executor) show(ctx context.Context) ([]node, error) {
	vals, err := e.ctl.Call(ctx, "rtpengine.show", "all")
	if err != nil {
		return nil, err
	}
	nodes := make([]node, 0, len(vals))
	for _, v := range vals {
		nodes = append(nodes, node{Row: Row{SetID: member(v, "set").Int, URL: member(v, "url").Str, Disabled: member(v, "disabled").Int != 0},
			Active: member(v, "active").Int != 0})
	}
	return nodes, nil
}

// shown checks that rtpengine.show all lists one node of set s.SetID, its
// member, disabled for good when s retires the set.
func (e *Executor) shown(ctx context.Context, s v1alpha1.SetAuthoritySpec) error {
	nodes, err := e.show(ctx)
	if err != nil {
		return err
	}
	var got []Row
	for _, n := range nodes {
		if n.SetID == s.SetID {
			got = append(got, n.Row)
		}
	}
	if len(got) != 1 || got[0].URL != s.Member || s.Disabled && !got[0].Disabled {
		return fmt.Errorf("%w: rtpengine.show all lists %+v of the set, want %s alone, disabled %t", errRefused, got, s.Member, s.Disabled)
	}
	return nil
}
