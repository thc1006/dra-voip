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

package sip

import (
	"errors"
	"slices"
	"time"
)

// Steady judges a call without re-INVITEs that was to run until its caller
// hung up at end, by the capture's clock: fails says why it ended before,
// or why its UAs did not hear each other by the oracle from a second after
// the 200 to a second before end. notes are as M13's.
func Steady(r Run, end time.Time) (fails, voids, notes []string) {
	length := r.lasted(end)
	r = r.untilStop(length)
	t0, _, c := r.setUp(length)
	for _, why := range []string{c.Refused, c.Early} {
		if why != "" {
			fails = append(fails, why)
		}
	}
	for _, u := range []struct {
		UA
		sent bool
	}{{r.A, true}, {r.B, false}} {
		if err := byeFirst(u.SIP, u.sent, t0.Add(length-r.Clock)); err != nil && !errors.Is(err, errNoBYE) {
			fails = append(fails, u.Name+": "+err.Error())
		}
	}
	_, voids = r.logged(nil, nil, nil)
	if c.Lost != "" {
		voids = append(voids, c.Lost)
	}
	media, mediaVoids, notes := r.callMedia(c, t0, length)
	return append(fails, media...), slices.Compact(append(voids, mediaVoids...)), notes
}

// lasted returns the time from the 200 to the INVITE of r's caller to end, by
// the capture's clock, or 0 without that 200, which setUp finds too.
func (r Run) lasted(end time.Time) time.Duration {
	start, _, ok := established(r.A.SIP)
	if at, _, seen := established(r.onBridge(r.callID())); seen {
		start, ok = at, true
	}
	if !ok {
		return 0
	}
	return end.Sub(start)
}
