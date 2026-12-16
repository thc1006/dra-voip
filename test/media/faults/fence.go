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

package faults

import (
	"errors"
	"fmt"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0b"
)

// Fence is the fencing of a lab domain by virsh destroy, which ran from
// Start to End on the lab host's clock (D13, N03).
type Fence struct {
	Domain string    `json:"domain"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
}

// CheckFence returns when f's domain stopped, from l, the lab host's
// record of every domain's events over the case, or why l does not prove
// the fence: the record must cover the case, and the domain must stop as
// Destroyed once, not before the destroy started, and never start or
// resume after it.
func CheckFence(l g0b.EventLog, f Fence) (time.Time, error) {
	if err := l.Covered(); err != nil {
		return time.Time{}, err
	}
	var stopped time.Time
	for _, e := range l.Events {
		switch {
		case e.Domain != f.Domain || e.Kind != "lifecycle":
		case e.Event == "Stopped" && e.Detail == "Destroyed" && stopped.IsZero():
			if e.At.Before(f.Start) {
				return time.Time{}, fmt.Errorf("%s stopped at %v, before the destroy at %v", f.Domain, e.At, f.Start)
			}
			stopped = e.At
		case !stopped.IsZero() && (e.Event == "Started" || e.Event == "Resumed" || e.Event == "Stopped"):
			return time.Time{}, fmt.Errorf("%s: %s %s at %v, after it was fenced", f.Domain, e.Event, e.Detail, e.At)
		}
	}
	if stopped.IsZero() {
		return time.Time{}, errors.New(f.Domain + " has no Stopped Destroyed event")
	}
	return stopped, nil
}
