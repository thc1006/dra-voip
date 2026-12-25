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

package m05

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// unread returns, as voids, why R's journal is not whole, if it is not.
func unread(cut error) []string {
	if cut == nil {
		return nil
	}
	return []string{cut.Error()}
}

// reached returns an error unless Kamailio sent R at least one request of
// command for c after td, and R accepted each in its journal records and
// forwarded it once to RTPengine, of the messages backend. A reply that
// cut, why records are not all, may have lost is no error.
func reached(c call, command string, td time.Time, records []journal.Record, cut error, backend []ngstream.Message) error {
	var errs []error
	n := 0
	for _, r := range c.ng["R"] {
		if r.Value["command"] != command || !r.At.After(td) {
			continue
		}
		n++
		id := r.Value["dra-request-id"]
		accepted := slices.ContainsFunc(records, func(j journal.Record) bool {
			return j.ID == id && j.Result == "ok" && !j.Warning
		})
		ended := g2.ReadToEnd(records, cut) || slices.ContainsFunc(records, func(j journal.Record) bool {
			return j.ID == id && (j.Kind == journal.Reply || j.Kind == journal.Unknown)
		})
		if !accepted && ended {
			errs = append(errs, fmt.Errorf("no accepted reply to the %s under cookie %s in R's journal", command, r.Cookie))
		}
		if f := g2.Forwards(r, backend); len(f) != 1 {
			errs = append(errs, fmt.Errorf("the %s under cookie %s reached R's RTPengine %d times, want once", command, r.Cookie, len(f)))
		}
	}
	if n == 0 {
		errs = append(errs, fmt.Errorf("no %s of Call-IDs %q from Kamailio to R after the cutoff", command, c.ids))
	}
	return errors.Join(errs...)
}

// answered judges m05-c2-answer: c2's answer after the cutoff td reached
// R, as reached says. cut voids it.
func answered(c2 call, td time.Time, records []journal.Record, cut error, backend []ngstream.Message) g1.Observation {
	var fails []string
	if err := reached(c2, "answer", td, records, cut, backend); err != nil {
		fails = append(fails, "c2: "+err.Error())
	}
	return g1.NewObservation("m05-c2-answer", fails, unread(cut))
}

// refusedN1 judges m05-n1: n1 left no record in R's journal records and
// no message on R's backend connections dirs. It voids when n1 sent no
// INVITE, and for cut, why records are not all.
func refusedN1(n1 call, records []journal.Record, cut error, dirs []ngstream.Direction) g1.Observation {
	fails, voids := []string(nil), unread(cut)
	if sent(n1, "INVITE", "").IsZero() {
		voids = append(voids, "the bridge capture has no INVITE of n1")
	}
	if slices.ContainsFunc(records, func(r journal.Record) bool { return slices.Contains(n1.ids, r.CallID) }) {
		fails = append(fails, fmt.Sprintf("R's journal has a record of n1, Call-IDs %q", n1.ids))
	}
	if m := backendOf(dirs, n1.ids); len(m) > 0 {
		fails = append(fails, "R's connection to RTPengine carries n1 under cookie "+m[0].Cookie)
	}
	return g1.NewObservation("m05-n1", fails, voids)
}

// dialog judges m05-c1-dialog: c1's offers, answers and delete after the
// cutoff td, those of its hold and resume and its end, reached R, as
// reached says, and Kamailio sent R2 no request of c1. cut voids it.
func dialog(c1 call, td time.Time, records []journal.Record, cut error, backend []ngstream.Message) g1.Observation {
	var fails []string
	for _, command := range []string{"offer", "answer", "delete"} {
		if err := reached(c1, command, td, records, cut, backend); err != nil {
			fails = append(fails, "c1: "+err.Error())
		}
	}
	for _, r := range c1.ng["R2"] {
		fails = append(fails, fmt.Sprintf("Kamailio sent R2 c1's %v under cookie %s", r.Value["command"], r.Cookie))
	}
	return g1.NewObservation("m05-c1-dialog", fails, unread(cut))
}
