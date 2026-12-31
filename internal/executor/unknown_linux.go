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
	"fmt"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// unknownTicks and unknownAfter bound how long the incarnation read may
// fail before the ControlTerm says Unknown.
const (
	unknownTicks = 3
	unknownAfter = 10 * time.Second
)

// markUnknown judges the last read of Kamailio's incarnation the tick
// made. Once it failed unknownTicks ticks in a row, or for unknownAfter,
// the ControlTerm says Unknown: Kamailio may be down, or up and admitting
// as before. An executor started during the outage keeps the Unknown it
// finds, and its time. A close made since that read last answered,
// confirmed or not, says that instead, unless the executor tried
// auth_ready 1 after it.
func (e *Executor) markUnknown(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.readErr == nil {
		e.ctlDown, e.ctlTicks, e.closed = time.Time{}, 0, false
		return e.endUnknown(ctx)
	}
	e.ctlTicks++
	// The steps of the tick report the ctl's error.
	if e.closed || e.unknownWhy != "" && e.admission == e.unknownWhy || e.ctlTicks < unknownTicks && time.Since(e.ctlDown) < unknownAfter {
		return nil
	}
	ct, err := e.kube.ControlTerms.Get(ctx, e.kube.Term)
	if err != nil {
		return err
	}
	why := ct.Status.AdmissionReason
	if ct.Status.Admission != "Unknown" {
		why = fmt.Sprintf("the reads of Kamailio's incarnation began to fail at %s: %v", e.ctlDown.UTC().Format(time.RFC3339), e.readErr)
		// A Kamailio fault may hold what the CRD refuses.
		why = strings.Map(func(r rune) rune {
			if r < ' ' || r > '~' || strings.ContainsRune(`"&<>\`, r) {
				return '?'
			}
			return r
		}, why)
		why = why[:min(len(why), 256)]
		if err := e.writeAdmission(ctx, "Unknown", why); err != nil {
			e.checked = false
			return err
		}
	}
	// A record lost or behind is closed again, with its Warning.
	e.admission, e.unknownWhy, e.warned = why, why, ""
	return nil
}

// endUnknown replaces an Unknown that no step of the tick replaced, which
// this executor wrote or found at its start, by the admission the record
// implies, if auth_ready agrees: Open when the record is open in the
// incarnation Kamailio holds, Closed when it is closed. The steps close a
// record lost, behind or of another incarnation.
func (e *Executor) endUnknown(ctx context.Context) error {
	if e.checked && (e.unknownWhy == "" || e.admission != e.unknownWhy) {
		return nil
	}
	ct, err := e.kube.ControlTerms.Get(ctx, e.kube.Term)
	if err != nil {
		return err
	}
	e.checked = true
	if ct.Status.Admission != "Unknown" {
		e.unknownWhy = ""
		return e.checkOpen(ctx, ct)
	}
	// Kept until written over, so that a failed attempt is tried again.
	// A record lost or behind is closed again, with its Warning.
	e.admission, e.unknownWhy, e.warned = ct.Status.AdmissionReason, ct.Status.AdmissionReason, ""
	r, err := e.load()
	if err != nil || r.Lost || r.TermBehind || r.Incarnation != e.readInc || r.behind(ct) {
		return nil
	}
	gate, err := e.shv(ctx, "auth_ready")
	if err != nil || r.Closed != (gate == 0) {
		return err
	}
	admission, reason := "Open", "the executor's record is open in incarnation "+r.Incarnation
	if r.Closed {
		admission, reason = "Closed", "new calls get 503 until every set is applied in incarnation "+r.Incarnation
	}
	// A write that failed may still have replaced Unknown.
	if err := e.writeAdmission(ctx, admission, reason); err != nil {
		e.checked, e.unknownWhy = false, ""
		return err
	}
	e.admission = reason
	return nil
}

// checkOpen says Closed on ct, with a Warning Event, if ct says Open and the
// record is open, but auth_ready is 0: an executor that closed Kamailio ended
// before it could say why.
func (e *Executor) checkOpen(ctx context.Context, ct *v1alpha1.ControlTerm) error {
	const reason = "auth_ready is 0, but the local record says that Kamailio is open; if it stays Closed, restart Kamailio's container"
	if ct.Status.Admission != "Open" && e.admission != reason {
		return nil
	}
	r, err := e.load()
	if err != nil {
		// Judged once the record can be read.
		e.checked = false
		return nil
	}
	if r.Closed || r.Lost || r.TermBehind || r.Incarnation != e.readInc || r.behind(ct) {
		return nil
	}
	gate, err := e.shv(ctx, "auth_ready")
	if err != nil {
		e.checked = false
		return err
	}
	if gate != 0 {
		return nil
	}
	if err := e.writeAdmission(ctx, "Closed", reason); err != nil {
		e.checked = false
		return err
	}
	e.admission = reason
	err = e.kube.Warn(ctx, "ClosedNotRecorded", reason)
	e.checked = err == nil
	return err
}
