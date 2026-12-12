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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// loadSet makes Kamailio of incarnation inc show set s.SetID as s says.
// When it does not, it writes the row of each SetAuthority that the set
// database lacks, or holds enabled while the spec disables it, and
// reloads, so that a reload never drops a set the database lost. Without
// a write it reloads at most once in an incarnation, as for a Kamailio
// that started before its database. A disabled row is never enabled
// again: the inventory only retires a set.
func (e *Executor) loadSet(ctx context.Context, inc string, s v1alpha1.SetAuthoritySpec) error {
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
	for _, r := range rows {
		disabled[Row{SetID: r.SetID, URL: r.URL}] = r.Disabled
	}
	l, err := e.kube.SetAuthorities.List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for _, sa := range l.Items {
		row := Row{SetID: sa.Spec.SetID, URL: sa.Spec.Member}
		if d, ok := disabled[row]; ok && (d || !sa.Spec.Disabled) {
			continue
		}
		e.loaded = ""
		row.Disabled = sa.Spec.Disabled
		if err := e.db.Put(ctx, row); err != nil {
			return err
		}
	}
	if e.loaded == inc {
		return notShown
	}
	if _, err := e.ctl.Call(ctx, "rtpengine.reload"); err != nil {
		return err
	}
	e.loaded = inc
	return e.shown(ctx, s)
}

// show returns every node that rtpengine.show all lists, as a row.
func (e *Executor) show(ctx context.Context) ([]Row, error) {
	nodes, err := e.ctl.Call(ctx, "rtpengine.show", "all")
	if err != nil {
		return nil, err
	}
	rows := make([]Row, 0, len(nodes))
	for _, n := range nodes {
		rows = append(rows, Row{SetID: member(n, "set").Int, URL: member(n, "url").Str, Disabled: member(n, "disabled").Int != 0})
	}
	return rows, nil
}

// shown checks that rtpengine.show all lists one node of set s.SetID: its
// member, disabled for good as s says.
func (e *Executor) shown(ctx context.Context, s v1alpha1.SetAuthoritySpec) error {
	rows, err := e.show(ctx)
	if err != nil {
		return err
	}
	var got []Row
	for _, r := range rows {
		if r.SetID == s.SetID {
			got = append(got, r)
		}
	}
	want := Row{SetID: s.SetID, URL: s.Member, Disabled: s.Disabled}
	if len(got) != 1 || got[0] != want {
		return fmt.Errorf("%w: rtpengine.show all lists %+v of the set, want %+v", errRefused, got, want)
	}
	return nil
}
