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

package g2

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// phases are a RelayEpoch's phases in the order dra-voip-node writes them.
var phases = []string{"Starting", "Serving", "Registrable", "Draining", "DrainComplete", "Quarantined", "Ended"}

// DrainedLine is what voip-relay logs once ReportDrainComplete is answered.
var DrainedLine = regexp.MustCompile(`^time=(\S+) level=INFO msg=drained epoch=(\S+) seq=(\d+)$`)

// Ordered returns fail unless re's relay ended its drain in order: seal,
// the journal's seal of re's epoch, is in relayLog with the relay's report
// of its drain complete, which came before record, the events of re's
// node, moved re's block from Draining to Cleaning; and in watch, a watch
// of RelayEpochs, re's phase never went back. A zero seal, one that was
// not read, is not compared. void is set when relayLog lacks that report,
// as a log cut short does.
func Ordered(re v1alpha1.RelayEpoch, seal journal.Record, relayLog []byte, record []events.Event, watch []byte) (fail, void error) {
	var errs []error
	var reported time.Time
	for line := range bytes.Lines(relayLog) {
		m := DrainedLine.FindSubmatch(bytes.TrimSpace(line))
		if m == nil || string(m[2]) != re.Spec.Epoch {
			continue
		}
		if seq, _ := strconv.ParseUint(string(m[3]), 10, 64); seal.Kind == journal.Seal && seq != seal.Seq {
			errs = append(errs, fmt.Errorf("the relay reported its drain complete at seq %d, but the journal's seal is at seq %d", seq, seal.Seq))
		}
		reported, _ = time.Parse(time.RFC3339Nano, string(m[1]))
	}
	if reported.IsZero() {
		void = fmt.Errorf("the relay's log has no drain complete of epoch %s", re.Spec.Epoch)
	}
	if cleaning := Moved(re, record, "Draining", "Cleaning"); !cleaning.IsZero() && !reported.Before(cleaning) {
		errs = append(errs, fmt.Errorf("block %s went to Cleaning at %s, not after the drain complete at %s",
			re.Spec.Block, cleaning.UTC().Format(time.TimeOnly), reported.UTC().Format(time.TimeOnly)))
	}
	seen, _ := watched(re.Name, watch) // Ended returns its error
	for k := 1; k < len(seen); k++ {
		if slices.Index(phases, seen[k]) < slices.Index(phases, seen[k-1]) {
			errs = append(errs, fmt.Errorf("RelayEpoch %s went from %s back to %s", re.Name, seen[k-1], seen[k]))
		}
	}
	return errors.Join(errs...), void
}

// Ended returns an error unless watch, a watch of RelayEpochs, has re's
// phase reach Ended last.
func Ended(re v1alpha1.RelayEpoch, watch []byte) error {
	seen, err := watched(re.Name, watch)
	if err == nil && (len(seen) == 0 || seen[len(seen)-1] != "Ended") {
		err = fmt.Errorf("RelayEpoch %s went through %q in the watch, want Ended last", re.Name, seen)
	}
	return err
}

// PhaseQuarantined returns an error if re, or its phase in watch, a watch of
// RelayEpochs, shows it quarantined.
func PhaseQuarantined(re v1alpha1.RelayEpoch, watch []byte) error {
	seen, _ := watched(re.Name, watch) // Ended returns its error
	if re.Status.Node.Phase == "Quarantined" || slices.Contains(seen, "Quarantined") {
		return fmt.Errorf("RelayEpoch %s was in phase Quarantined", re.Name)
	}
	return nil
}

// WrongMove returns an error for a move of re's block that record, though
// it may lack events, shows and no planned drain has: to Quarantined, or from
// a state of the drain past the next. It looks from re's epoch-ready until
// the block is Available or another relay's.
func WrongMove(re v1alpha1.RelayEpoch, record []events.Event) error {
	next := map[string]string{"Serving": "Draining", "Draining": "Cleaning", "Cleaning": "Cooling", "Cooling": "Available"}
	ready := false
	for _, e := range record {
		var d struct{ Epoch, Block, From, To string }
		if json.Unmarshal(e.Data, &d) != nil || d.Block != re.Spec.Block {
			continue
		}
		switch want := next[d.From]; {
		case e.Kind == "epoch-ready":
			ready = d.Epoch == re.Spec.Epoch
		case !ready || e.Kind != "block-state":
		case slices.Contains([]string{"Available", "Prepared", "Starting"}, d.From):
			return nil // the next relay's
		case d.To == "Quarantined" || want != "" && d.To != want:
			return fmt.Errorf("block %s went from %s to %s", d.Block, d.From, d.To)
		case d.To == "Available":
			return nil
		}
	}
	return nil
}

// Moved returns when record, the events of re's node, first moved re's
// block from state from to state to, or the zero time. What
// came before re's epoch-ready was of an earlier relay.
func Moved(re v1alpha1.RelayEpoch, record []events.Event, from, to string) time.Time {
	ready := slices.IndexFunc(record, func(e events.Event) bool {
		var d struct{ Epoch string }
		return e.Kind == "epoch-ready" && json.Unmarshal(e.Data, &d) == nil && d.Epoch == re.Spec.Epoch
	})
	for _, e := range record[ready+1:] {
		var d struct{ Block, From, To string }
		if e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil && d.Block == re.Spec.Block && d.From == from && d.To == to {
			return time.Unix(0, e.Realtime)
		}
	}
	return time.Time{}
}

// watched returns the phases of RelayEpoch name in watch, the output of
// kubectl get --watch --output-watch-events -o json, without repeats.
func watched(name string, watch []byte) ([]string, error) {
	var seen []string
	res, err := epochVersions(watch)
	for _, re := range res {
		if p := re.Status.Node.Phase; re.Name == name && p != "" && (len(seen) == 0 || seen[len(seen)-1] != p) {
			seen = append(seen, p)
		}
	}
	return seen, err
}

// epochVersions returns the RelayEpochs of watch, one for each event.
func epochVersions(watch []byte) ([]v1alpha1.RelayEpoch, error) {
	var res []v1alpha1.RelayEpoch
	dec := json.NewDecoder(bytes.NewReader(watch))
	for {
		var ev struct{ Object v1alpha1.RelayEpoch }
		// The watch was stopped, perhaps in an object.
		if err := dec.Decode(&ev); err == io.EOF || err == io.ErrUnexpectedEOF {
			return res, nil
		} else if err != nil {
			return res, fmt.Errorf("the watch of RelayEpochs: %w", err)
		}
		res = append(res, ev.Object)
	}
}

// LastSeen returns the last RelayEpoch of epoch in watch, a watch of
// RelayEpochs, or else one with only its block, from epoch's epoch-ready in
// record. It has no block when neither names one.
func LastSeen(epoch string, watch []byte, record []events.Event) v1alpha1.RelayEpoch {
	res, _ := epochVersions(watch)
	for _, re := range slices.Backward(res) {
		if re.Spec.Epoch == epoch {
			return re
		}
	}
	re := v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{Epoch: epoch}}
	for _, e := range record {
		var d struct{ Epoch, Block string }
		if e.Kind == "epoch-ready" && json.Unmarshal(e.Data, &d) == nil && d.Epoch == epoch {
			re.Spec.Block = d.Block
		}
	}
	return re
}
