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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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

// Reenable enables again the member of each set that the record makes
// available and that Kamailio disabled for a while because it did not
// answer a command: with ping_interval 0 nothing else enables it for the
// calls it already carries. While the record is lost it does nothing.
func (e *Executor) Reenable(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	rec, err := e.record(ctx)
	if err != nil {
		return err
	}
	l, err := e.kube.SetAuthorities.List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	nodes, err := e.show(ctx)
	if err != nil {
		return err
	}
	inactive, sets := map[string]bool{}, map[string]int{}
	for _, n := range nodes {
		sets[n.URL]++
		if !n.Disabled && !n.Active {
			inactive[n.URL] = true
		}
	}
	var errs []error
	for _, sa := range l.Items {
		url := sa.Spec.Member
		if !available(rec, sa.Spec.SetID) || sa.Spec.Disabled || !inactive[url] {
			delete(e.retries, url)
			continue
		}
		// rtpengine.enable changes every node of the URL.
		if sets[url] > 1 {
			errs = append(errs, fmt.Errorf("member %s of set %d is in another set too", url, sa.Spec.SetID))
			continue
		}
		r := e.retries[url]
		if time.Now().Before(r.at) {
			continue
		}
		_, err := e.ctl.Call(ctx, "rtpengine.enable", url, 1)
		errs = append(errs, err)
		// The wait starts once the ping has ended.
		r.wait = min(max(2*r.wait, firstRetry), maxRetry)
		r.at = time.Now().Add(r.wait)
		e.retries[url] = r
	}
	return errors.Join(errs...)
}
