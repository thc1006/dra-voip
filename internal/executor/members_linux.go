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
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// firstRetry and maxRetry bound the wait before enable or Reenable tries
// again a member that did not become active. After 60 s,
// rtpengine_disable_tout, Kamailio pings it itself.
const (
	firstRetry = 5 * time.Second
	maxRetry   = 60 * time.Second
)

// retry is when the executor enables a member again that did not become
// active, and how long it waited before that, for one revision of its set
// in one incarnation of Kamailio.
type retry struct {
	revision    int64
	incarnation string
	at          time.Time
	wait        time.Duration
}

// retryOf returns the wait of s's member, or none when s or Kamailio
// changed since the last try.
func (e *Executor) retryOf(s v1alpha1.SetAuthoritySpec, incarnation string) retry {
	if r := e.retries[Row{SetID: s.SetID, URL: s.Member}]; r.revision == s.Revision && r.incarnation == incarnation {
		return r
	}
	return retry{revision: s.Revision, incarnation: incarnation}
}

// putOff makes the next try of s's member wait twice as long as the last.
// The wait starts now, when the try has ended.
func (e *Executor) putOff(s v1alpha1.SetAuthoritySpec, incarnation string) {
	r := e.retryOf(s, incarnation)
	r.wait = min(max(2*r.wait, firstRetry), maxRetry)
	r.at = time.Now().Add(r.wait)
	e.retries[Row{SetID: s.SetID, URL: s.Member}] = r
}

// Reenable enables again the member of each set that the record makes
// available and that Kamailio disabled for a while because it did not
// answer a command: with ping_interval 0 nothing else enables it for the
// calls it already carries. It leaves out the member of a silent relay. A
// member disabled for good is enabled once its relay answers if its row is
// disabled too and no spec makes the set unavailable. One that an
// administrator disabled in Kamailio alone has an enabled row, until its
// relay is silent. Reenable disables for good an enabled member when neither
// the record nor a spec that Apply would take makes its set available. It
// first writes the rows of the set database, removes the members that no
// SetAuthority of list, all there are, names, and reloads an open Kamailio
// for a row it lacks. While the record is lost it only writes the rows,
// with no set available.
func (e *Executor) Reenable(ctx context.Context, list []v1alpha1.SetAuthority) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	// A call that ends before dropRows starts its count again.
	missed := e.unlisted
	e.unlisted = nil
	rec, err := e.record(ctx)
	if err != nil && !errors.Is(err, ErrRecordLost) {
		return err
	}
	// Without nodes, writeRows takes every set for one that Kamailio lacks.
	nodes, showErr := e.show(ctx)
	rows, rowsErr := e.db.Rows(ctx)
	waits := false
	if rowsErr == nil {
		waits, rowsErr = e.writeRows(ctx, rec, rows, nodes, list, false)
	}
	if err := errors.Join(err, showErr); err != nil {
		return errors.Join(err, rowsErr)
	}
	if rowsErr == nil {
		reloaded, err := e.dropRows(ctx, rec, missed, rows, nodes, list)
		// Apply reloads for no set without a SetAuthority.
		if !reloaded && waits && !rec.Closed && !rec.TermBehind {
			rerr := e.reload(ctx, rec)
			reloaded, err = rerr == nil, errors.Join(err, rerr)
		}
		if reloaded {
			// Kamailio may have reloaded, so nodes is out of date.
			return err
		}
		rowsErr = err
	}
	enabled, inactive, sets := map[Row]bool{}, map[Row]bool{}, map[string]int{}
	for _, n := range nodes {
		sets[n.URL]++
		k := Row{SetID: n.SetID, URL: n.URL}
		ours := slices.Contains(e.rows, Row{SetID: n.SetID, URL: n.URL, Disabled: true}) && e.relays[n.URL].answers()
		enabled[k], inactive[k] = !n.Disabled, !n.Active && (!n.Disabled || ours)
	}
	errs := []error{rowsErr}
	// An available set without a SetAuthority may have calls too.
	for id := range rec.Sets {
		url := applied(rec, id).Member
		if available(rec, id, url) && !slices.ContainsFunc(list, func(sa v1alpha1.SetAuthority) bool { return sa.Spec.SetID == id }) {
			list = append(list, v1alpha1.SetAuthority{Spec: v1alpha1.SetAuthoritySpec{SetID: id, Member: url, Available: true}})
		}
	}
	for _, sa := range list {
		url := sa.Spec.Member
		k := Row{SetID: sa.Spec.SetID, URL: url}
		on, wanted := available(rec, sa.Spec.SetID, url), sa.Spec.Available && !sa.Spec.Disabled
		// Without a record of the set, as after Recover, the spec counts.
		if a, ok := rec.Sets[sa.Spec.SetID]; ok && (rec.TermBehind || sa.Spec.Term != rec.Term || sa.Spec.Revision <= a.Revision) {
			wanted = false
		}
		off := enabled[k] && !on && !wanted
		if !off && (sa.Spec.Disabled || !inactive[k]) {
			delete(e.retries, k)
			continue
		}
		// The wait may be Apply's, for a set it refused.
		if !off && !on {
			continue
		}
		// rtpengine.enable changes every node of the URL.
		if sets[url] > 1 {
			errs = append(errs, fmt.Errorf("member %s of set %d is in another set too", url, sa.Spec.SetID))
			continue
		}
		if off {
			delete(e.retries, k)
			errs = append(errs, e.disableUnavailable(ctx, rec, sa))
			continue
		}
		// The record may be older than the spec.
		if !enabled[k] && !sa.Spec.Available || e.relays[url].silent() || time.Now().Before(e.retryOf(sa.Spec, rec.Incarnation).at) {
			continue
		}
		_, err := e.ctl.Call(ctx, "rtpengine.enable", url, 1)
		errs = append(errs, err)
		e.putOff(sa.Spec, rec.Incarnation)
	}
	return errors.Join(errs...)
}

// disableUnavailable disables for good the member of listed, unless the spec
// changed since the list: Apply may have enabled the member for the new
// one. While the record is closed there is no Event: Reopen applies every
// set.
func (e *Executor) disableUnavailable(ctx context.Context, rec Record, listed v1alpha1.SetAuthority) error {
	sa, err := e.kube.SetAuthorities.Get(ctx, listed.Name)
	if err != nil || sa.Spec != listed.Spec {
		return err
	}
	if _, err := e.ctl.Call(ctx, "rtpengine.enable", sa.Spec.Member, 0); err != nil || rec.Closed {
		return err
	}
	return e.kube.Warn(ctx, "MemberEnabled", fmt.Sprintf("member %s of set %d was enabled in Kamailio while the set is not available; "+
		"the executor disabled it", sa.Spec.Member, sa.Spec.SetID))
}
