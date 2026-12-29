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
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// rtpengineLine is an RTPengine log line: seconds, microseconds, call, rest.
var rtpengineLine = regexp.MustCompile(`^\[(\d+)\.(\d{6})\] \w+: (?:\[([^\]]+)\]: )?(.*)$`)

// dropped judges m05-c5-dropped: in R's log relayLog, RTPengine wrote c5's
// final packet stats, which it does when it drops a call, before the
// gate's last list ahead of R's drained line of epoch, and RTPengine did
// not shut down before that line. The gate seals R's journal only after a
// list in which RTPengine has no call. c5 has the tries that R accepted,
// and voids without one. A log without that line is cut, and voids:
// m05-drain fails when R did not drain. A shutdown is then no fail with
// other evidence, ended, that RTPengine ran until the drain ended.
func dropped(c5 call, relayLog []byte, epoch string, ended bool) g1.Observation {
	var fails, voids []string
	var drained, statsAt, listAt time.Time
	var down []string
	for line := range bytes.Lines(relayLog) {
		line = bytes.TrimSpace(line)
		if m := g2.DrainedLine.FindSubmatch(line); m != nil && string(m[2]) == epoch {
			drained, _ = time.Parse(time.RFC3339Nano, string(m[1]))
			break
		}
		m := rtpengineLine.FindSubmatch(line)
		if m == nil {
			continue
		}
		sec, _ := strconv.ParseInt(string(m[1]), 10, 64)
		us, _ := strconv.ParseInt(string(m[2]), 10, 64)
		at := time.Unix(sec, us*1000)
		switch rest := string(m[4]); {
		case slices.Contains(c5.ids, string(m[3])) && rest == "[core] Final packet stats:":
			statsAt = at
		case strings.HasPrefix(rest, "[control] Received command 'list' "):
			listAt = at
		case strings.HasSuffix(rest, " shutting down"):
			down = append(down, string(line))
		}
	}
	switch {
	case drained.IsZero():
		voids = append(voids, "R's log has no drained line of epoch "+epoch)
		if ended {
			down = nil
		}
	case len(c5.ids) == 0:
		voids = append(voids, "no try of c5 is known that R accepted")
	case statsAt.IsZero() || !statsAt.Before(listAt):
		fails = append(fails, fmt.Sprintf("RTPengine dropped c5 at %v, not before the gate's last list at %v", statsAt, listAt))
	}
	for _, l := range down {
		fails = append(fails, "RTPengine shut down before the drain ended: "+l)
	}
	return g1.NewObservation("m05-c5-dropped", fails, voids)
}

// served returns an error when Kamailio sent R a request of cs that R's
// journal records have at or after cleaning, when R's block went to
// Cleaning: the journal had no seal yet.
func served(cs map[string]call, records []journal.Record, cleaning time.Time) error {
	var last ngstream.Message
	for _, c := range cs {
		for _, m := range c.ng["R"] {
			if m.At.After(last.At) && slices.ContainsFunc(records, func(r journal.Record) bool { return r.Kind == journal.Request && r.ID == m.Value["dra-request-id"] }) {
				last = m
			}
		}
	}
	if cleaning.IsZero() || last.At.Before(cleaning) {
		return nil
	}
	return fmt.Errorf("block went to Cleaning at %s, but R served the %v of %v at %s",
		cleaning.UTC().Format(time.RFC3339Nano), last.Value["command"], last.Value["call-id"], last.At.UTC().Format(time.RFC3339Nano))
}

// unended returns why R's drain need not have ended, if so: the driver's
// log trigger does not say that it waited for that, its step 8, or R still
// waits for one of calls. R's gate, whose messages are in l, got no delete
// of that call and sent RTPengine none, and R's journal does not say that
// it ended: gone, dropped, deleted by the gate itself, or to be so for its
// tombstone. The driver holds the gate's own delete of c4 beyond step 8.
func unended(trigger []gatefault.HoldEvent, l gatefault.Late, calls []string) error {
	if _, waited := gatefault.At(trigger, "action 8"); !waited {
		return errors.New("the driver did not wait for the end of R's drain")
	}
	waits := slices.DeleteFunc(slices.Clone(calls), func(id string) bool {
		return slices.ContainsFunc(l.Gate, func(u capture.UDP) bool {
			_, d, ok := gatefault.Datagram(u.Payload)
			return ok && d["command"] == "delete" && d["call-id"] == id
		}) || slices.ContainsFunc(backendOf(l.Backend, []string{id}), func(m ngstream.Message) bool {
			return m.Value["command"] == "delete"
		}) || slices.ContainsFunc(l.Journal, func(r journal.Record) bool {
			own := r.Kind == journal.Reply && r.ID == "" && r.Result == "ok"
			return r.CallID == id && (own || r.Kind == journal.Gone || r.Kind == journal.Dropped ||
				r.Kind == journal.TombstoneSet && !strings.HasPrefix(id, "m05c4-"))
		})
	})
	if len(waits) == 0 {
		return nil
	}
	return fmt.Errorf("the drain waits for %q, of which R's gate got no delete", waits)
}

// misdrained returns an error for what no drain of re's block has, one cut
// short included: an end other than the planned one, a wrong move of the
// block, a BlockQuarantine of it, or a journal, with records, that ended
// or whose relay's log has its drain complete, at drained, and that is not
// well sealed, as unsealed says.
func misdrained(re v1alpha1.RelayEpoch, record []events.Event, quarantines []v1alpha1.BlockQuarantine, records []journal.Record, drained time.Time, unsealed error) error {
	errs := []error{g2.WrongMove(re, record)}
	if s := re.Status.Node; s.EndReason != "" && s.EndReason != "PlannedEnd" {
		errs = append(errs, fmt.Errorf("RelayEpoch %s ended for %q, want PlannedEnd", re.Name, s.EndReason))
	}
	for _, q := range quarantines {
		if q.Spec.Block == re.Spec.Block {
			errs = append(errs, fmt.Errorf("BlockQuarantine %s names block %s for %s", q.Name, q.Spec.Block, q.Spec.Reason))
		}
	}
	if !drained.IsZero() || slices.ContainsFunc(records, func(r journal.Record) bool { return r.Kind == journal.Seal || r.Kind == journal.Terminated }) {
		errs = append(errs, unsealed)
	}
	return errors.Join(errs...)
}

// drain judges m05-drain from what g2.Drained, g2.Ordered and served say
// of R's epoch: it ended for its planned end, its block was not
// quarantined, and its drain ended in order. Each line of their errors is
// a fail. void is why its order could not be judged, if so, a
// line each.
func drain(void error, checks ...error) g1.Observation {
	var fails, voids []string
	if void != nil {
		voids = strings.Split(void.Error(), "\n")
	}
	for _, err := range checks {
		if err != nil {
			fails = append(fails, strings.Split(err.Error(), "\n")...)
		}
	}
	return g1.NewObservation("m05-drain", fails, voids)
}
