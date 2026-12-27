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
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// firstRetry and maxRetry bound the wait before a member that did not
// answer is pinged again: each ping can stall every set for 5 s, and
// after 60 s, rtpengine_disable_tout, Kamailio pings it itself.
const (
	firstRetry = 5 * time.Second
	maxRetry   = 60 * time.Second
)

// retry is when the executor tries a member that did not answer again,
// and how long it waited before that.
type retry struct {
	at   time.Time
	wait time.Duration
}

// Reenable enables again the member of each set of list that the record
// makes available and that Kamailio disabled for a while because it did
// not answer a command: with ping_interval 0 nothing else enables it for
// the calls it already carries. It disables for good an enabled member when
// neither the record nor a spec that Apply would take makes its set
// available. It first writes the rows of the set database. While the record
// is lost it does only that, with no set available.
func (e *Executor) Reenable(ctx context.Context, list []v1alpha1.SetAuthority) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	rec, err := e.record(ctx)
	if err != nil && !errors.Is(err, ErrRecordLost) {
		return err
	}
	_, rowsErr := e.writeRows(ctx, rec, list)
	if err != nil {
		return errors.Join(err, rowsErr)
	}
	nodes, err := e.show(ctx)
	if err != nil {
		return errors.Join(rowsErr, err)
	}
	enabled, inactive, sets := map[Row]bool{}, map[Row]bool{}, map[string]int{}
	for _, n := range nodes {
		sets[n.URL]++
		k := Row{SetID: n.SetID, URL: n.URL}
		enabled[k], inactive[k] = !n.Disabled, !n.Disabled && !n.Active
	}
	errs := []error{rowsErr}
	for _, sa := range list {
		url := sa.Spec.Member
		k := Row{SetID: sa.Spec.SetID, URL: url}
		on, wanted := available(rec, sa.Spec.SetID, url), sa.Spec.Available && !sa.Spec.Disabled
		// Without a record of the set, as after Recover, the spec counts.
		if a, ok := rec.Sets[sa.Spec.SetID]; ok && (rec.TermBehind || sa.Spec.Term != rec.Term || sa.Spec.Revision <= a.Revision) {
			wanted = false
		}
		off := enabled[k] && !on && !wanted
		if !off && (!on || sa.Spec.Disabled || !inactive[k]) {
			delete(e.retries, k)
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
		r := e.retries[k]
		if time.Now().Before(r.at) {
			continue
		}
		_, err := e.ctl.Call(ctx, "rtpengine.enable", url, 1)
		errs = append(errs, err)
		// The wait starts once the ping has ended.
		r.wait = min(max(2*r.wait, firstRetry), maxRetry)
		r.at = time.Now().Add(r.wait)
		e.retries[k] = r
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
