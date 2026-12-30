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

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// A UA is taken to stop its media within stopMargin of a reply that ends its
// call, and within byeTime and stopMargin of a BYE it sent, a transaction of
// at most 32 s on a clock at 0.9 times 0.99 of real time or faster. In the lab
// pjsua and test/media/sipua took 1 ms and 0.2 s; no other UA was measured.
const (
	stopMargin = 5 * time.Second
	byeTime    = 32 * time.Second * 1000 / 891
)

// clockLate is the age of evt's now, written each second, that gets a Warning.
const clockLate = 10 * time.Second

// Evidence answers, in status.kamailio, each evidence request that a node
// wrote for a RelayEpoch and that has no answer yet, from one read of
// Kamailio after them. It marks the unmarked RelayEpochs of the record's
// relays first, and answers those in the next tick. The record's Unmarked
// loses the relays that need no mark any more.
func (e *Executor) Evidence(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	l, err := e.kube.RelayEpochs.List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	var asked []v1alpha1.RelayEpoch
	var sets []int32
	var errs []error
	// The first steps report a record that does not load or is lost.
	last, lerr := e.load()
	if left := needMark(last.Unmarked, l.Items); len(left) < len(last.Unmarked) {
		last.Unmarked = left
		errs = append(errs, e.save(last))
	}
	if lerr != nil && !errors.Is(lerr, ErrRecordLost) {
		// Kamailio still has relays that the file cannot give.
		relays, err := e.counted(ctx)
		last.Unmarked, errs = relays, append(errs, err)
	}
	for _, re := range l.Items {
		if unmarked(&re) && last.hasRelay(&re) {
			// The next tick answers it.
			errs = append(errs, e.mark(ctx, &re))
			continue
		}
		if n := re.Status.Node.EvidenceRequest; n != "" && n != re.Status.Kamailio.Evidence.Nonce {
			asked = append(asked, re)
			sets = append(sets, re.Spec.SetID)
		}
	}
	if len(asked) == 0 {
		return errors.Join(errs...)
	}
	// As for a witness, a lost record gives no answer.
	rec, err := e.record(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	r, err := e.read(ctx, sets)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	e.warnClock(ctx, r)
	enabled, err := e.enabledSets(ctx, rec)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	r.closed = slices.DeleteFunc(r.closed, func(id int32) bool { return enabled[id] })
	for _, re := range asked {
		ev, err := r.evidence(&re)
		if err == nil {
			re.Status.Kamailio.Evidence = ev
			_, err = e.kube.RelayEpochs.UpdateStatus(ctx, &re)
		}
		// The node wrote its status meanwhile: the next tick answers.
		if err != nil && !apierrors.IsConflict(err) {
			errs = append(errs, fmt.Errorf("evidence of RelayEpoch %s: %w", re.Name, err))
		}
	}
	return errors.Join(errs...)
}

// warnClock records a Warning Event when the now of r's evt is late, once
// until a reading finds it on time: while now stands still, so does the
// wait of the blocks being cleaned.
func (e *Executor) warnClock(ctx context.Context, r reading) {
	_, wall, _ := strings.Cut(r.evt["now"].Str, ":")
	s, err := strconv.ParseInt(wall, 10, 64)
	// waitLeft reports a now that cannot be read.
	if err != nil {
		return
	}
	late := r.time.Sub(time.Unix(s, 0))
	if late > clockLate && !e.clockWarned {
		_ = e.kube.Warn(ctx, "EvidenceClock", fmt.Sprintf("Kamailio last wrote the clock of its evidence %v ago, and does so each second when it runs well", late.Round(time.Second)))
	}
	e.clockWarned = late > clockLate
}

// enabledSets returns the sets that rec makes available, or whose member
// the set database or Kamailio has enabled. The member of any other set
// stays disabled over a reload.
func (e *Executor) enabledSets(ctx context.Context, rec Record) (map[int32]bool, error) {
	// Read first: Kamailio may load the rows at any time.
	rows, err := e.db.Rows(ctx)
	if err != nil {
		return nil, err
	}
	nodes, err := e.show(ctx)
	if err != nil {
		return nil, err
	}
	for _, n := range nodes {
		rows = append(rows, n.Row)
	}
	enabled := map[int32]bool{}
	for id := range rec.Sets {
		enabled[id] = available(rec, id, applied(rec, id).Member)
	}
	for _, row := range rows {
		enabled[row.SetID] = enabled[row.SetID] || !row.Disabled
	}
	return enabled, nil
}

// needMark returns those of relays whose RelayEpoch in epochs has neither a
// registration nor a mark yet. A Quarantined block stays so without one.
func needMark(relays []string, epochs []v1alpha1.RelayEpoch) []string {
	return slices.DeleteFunc(slices.Clone(relays), func(relay string) bool {
		return !slices.ContainsFunc(epochs, func(re v1alpha1.RelayEpoch) bool {
			k := re.Status.Kamailio
			return relayOfEpoch(&re) == relay && !k.Registered && !k.Candidate && re.Status.Node.Phase != "Quarantined"
		})
	})
}

// evidence is what r says of the calls of re. A dialog without its tuple
// may be one of them. Without the token of re's first registration in r,
// Kamailio restarted since and lost evidence, or the token is not known:
// the node must not trust the answer, and r's evo and evt are not read.
func (r reading) evidence(re *v1alpha1.RelayEpoch) (v1alpha1.CleaningEvidence, error) {
	first := re.Status.Kamailio.Token
	ev := v1alpha1.CleaningEvidence{Nonce: re.Status.Node.EvidenceRequest, FirstToken: first, ReadTime: r.time.UTC().Format(time.RFC3339Nano)}
	if first == "" || r.token != first {
		ev.Untrusted = true
		return ev, nil
	}
	t := tuple{re.Spec.SetID, re.Spec.ClaimUID, re.Spec.Epoch}
	left, err := r.waitLeft(t)
	if err != nil {
		return ev, err
	}
	ev.TokenStable, ev.RemainingWaitMillis = true, left.Milliseconds()
	ev.OutOfCandidates, ev.Profiles = slices.Contains(r.closed, t.set), r.unattributed
	if c := r.counts[t]; c != nil {
		ev.Profiles += c.Dialogs
		ev.Unterminated = c.TerminalOutstanding
	}
	return ev, nil
}

// waitLeft is how long, in whole milliseconds rounded up, until each UA of
// t's calls has stopped its media: from the last BYE that a UA sent and
// the last reply that ended a call, both in seconds of the clock that
// evt's now has in nanoseconds. That clock runs at most 1% fast. A missing
// key of t in evo or evt gives an error, not 0.
func (r reading) waitLeft(t tuple) (time.Duration, error) {
	ns, _, _ := strings.Cut(r.evt["now"].Str, ":")
	now, err := strconv.ParseInt(ns, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("evt now is %+v", r.evt["now"])
	}
	key := fmt.Sprintf("%d:%s:%s", t.set, t.claim, t.epoch)
	if _, ok := r.evo[key]; !ok {
		return 0, fmt.Errorf("evo has no %s", key)
	}
	var left time.Duration
	for k, bound := range map[string]time.Duration{":b": byeTime + stopMargin, ":r": stopMargin} {
		v, ok := r.evt[key+k]
		if !ok || v.Kind != binrpc.Int {
			return 0, fmt.Errorf("evt %s is %+v", key+k, v)
		}
		if v.Int == 0 {
			continue
		}
		passed := time.Duration(now) - time.Duration(v.Int)*time.Second
		left = max(left, bound-passed+max(passed, 0)/101+time.Millisecond-1)
	}
	return left.Truncate(time.Millisecond), nil
}
