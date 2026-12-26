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

package m04

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// Watched is a version of an EndpointOwnership that a watch got at At.
type Watched struct {
	At time.Time
	EO v1alpha1.EndpointOwnership
}

// ReadWatch reads b's lines, each a watch event of an EndpointOwnership
// and "at", when the driver got it in Unix seconds. It gives a zero Watched
// for a line that it cannot read, and names it in its error.
func ReadWatch(b []byte) ([]Watched, error) {
	var out []Watched
	var errs []error
	for i, l := range slices.Collect(bytes.Lines(b)) {
		var line struct {
			At    float64
			Event struct{ Object v1alpha1.EndpointOwnership }
		}
		if err := json.Unmarshal(l, &line); err != nil {
			errs = append(errs, fmt.Errorf("watch line %d: %w", i+1, err))
			out = append(out, Watched{})
			continue
		}
		out = append(out, Watched{unix(line.At), line.Event.Object})
	}
	return out, errors.Join(errs...)
}

// Witness returns an error unless the witness request of block 2's
// addition, lastRequest's, got its answer: from Kamailio, with set2
// closed, no dialog on set1 under a claim or epoch other than claim and
// epoch, and call A's dialog counted there if it was read before upUntil.
func Witness(watch []Watched, set1, set2 int32, claim, epoch string, upUntil time.Time) error {
	nonce, err := lastRequest(watch, set2)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(watch, func(w Watched) bool { return w.EO.Status.Witness.Nonce == nonce })
	w := watch[i].EO.Status.Witness
	var errs []error
	if w.Source != v1alpha1.WitnessSourceKamailio || !slices.Contains(w.ClosedSetIDs, set2) {
		errs = append(errs, fmt.Errorf("witness %s has source %q and closed sets %v, want kamailio and set %d", nonce, w.Source, w.ClosedSetIDs, set2))
	}
	counted := false
	for _, c := range w.Counts {
		switch {
		case c.SetID != set1:
		case c.ClaimUID != claim || c.Epoch != epoch:
			errs = append(errs, fmt.Errorf("witness %s counts set %d under claim %s epoch %s, want %s and %s", nonce, set1, c.ClaimUID, c.Epoch, claim, epoch))
		case c.Dialogs >= 1:
			counted = true
		}
	}
	if at, _ := time.Parse(time.RFC3339Nano, w.ReadTime); !counted && at.Before(upUntil) {
		errs = append(errs, fmt.Errorf("witness %s counts no dialog on set %d under claim %s epoch %s", nonce, set1, claim, epoch))
	}
	return errors.Join(errs...)
}

// lastRequest returns the nonce of the witness request that block 2's
// addition used, by the watch's order alone: the last request naming set
// before its record's generation first advances after such a request,
// which the node's commit of the addition does, if its answer came by
// then. Else it returns an error, void if the watch lacks a line or ends
// before a record with set advanced its generation.
func lastRequest(watch []Watched, set int32) (string, error) {
	gen := map[string]int64{}
	record, asked, answered := "", "", ""
	committed, lost := false, false
	for _, w := range watch {
		s, name := w.EO.Status, w.EO.Name
		lost = lost || name == ""
		if g, ok := gen[name]; ok && s.Generation > g {
			if name == record && answered == asked {
				return asked, nil
			}
			committed = committed || slices.ContainsFunc(w.EO.Spec.Blocks, func(b v1alpha1.BlockEntry) bool { return b.KamailioSetID == set })
			if name == record {
				break
			}
		}
		gen[name] = s.Generation
		if slices.Contains(s.WitnessRequest.SetIDs, set) {
			record, asked = name, s.WitnessRequest.Nonce
		}
		if name == record && s.Witness.Nonce == asked {
			answered = asked
		}
	}
	switch {
	case lost:
		return "", fmt.Errorf("eo-watch.jsonl lacks a line, and shows no answered request that named set %d: %w", set, ErrVoid)
	case !committed:
		return "", fmt.Errorf("eo-watch.jsonl ends before a record with set %d advanced its generation: %w", set, ErrVoid)
	}
	return "", fmt.Errorf("no witness request named set %d and was answered before its record's generation advanced", set)
}

// NotHeld returns an error if, from from to to, nodeLog, a dra-voip-node's
// log, has a periodic round that failed on dialogs on block1 or set1, or
// if quarantines name block1 or block2. Without one, a log that was not
// read whole is ErrVoid.
func NotHeld(nodeLog []byte, from, to time.Time, block1, block2 string, set1 int32, quarantines []v1alpha1.BlockQuarantine) error {
	var errs []error
	onSet := regexp.MustCompile(fmt.Sprintf(`dialogs .*\bon set %d\b`, set1))
	// A line of the log, an event under load, can pass bufio.Scanner's limit.
	for b := range bytes.Lines(nodeLog) {
		l := strings.TrimSuffix(string(b), "\n")
		if !strings.Contains(l, "periodic round failed") {
			continue
		}
		// The log's times are whole seconds.
		at, err := time.Parse("2006/01/02 15:04:05", l[:19])
		if err != nil || at.Before(from.Truncate(time.Second)) || at.After(to) {
			continue
		}
		if strings.Contains(l, "dialogs on block "+block1) || onSet.MatchString(l) {
			errs = append(errs, fmt.Errorf("dialogs held back the addition: %s", l))
		}
	}
	err := errors.Join(append(errs, Quarantined(quarantines, block1, block2))...)
	if cut := g1.LogCut(nodeLog); cut != nil && err == nil {
		return fmt.Errorf("the holder's log: %w: %w", cut, ErrVoid)
	} else if cut != nil {
		return errors.Join(err, fmt.Errorf("the holder's log: %w", cut))
	}
	return err
}

// Quarantined returns an error for each of quarantines that names one of
// blocks.
func Quarantined(quarantines []v1alpha1.BlockQuarantine, blocks ...string) error {
	var errs []error
	for _, q := range quarantines {
		if slices.Contains(blocks, q.Spec.Block) {
			errs = append(errs, fmt.Errorf("BlockQuarantine %s names block %s", q.Name, q.Spec.Block))
		}
	}
	return errors.Join(errs...)
}

// Untouched returns an error if a version of record in watch, from the
// first, has a witness request naming set2 or a spec other than the
// first's: block 2's addition to another record left it alone. A watch
// without record is void.
func Untouched(watch []Watched, record string, set2 int32) error {
	var first *v1alpha1.EndpointOwnershipSpec
	var errs []error
	for _, w := range watch {
		if w.EO.Name != record {
			continue
		}
		if first == nil {
			first = &w.EO.Spec
		}
		if slices.Contains(w.EO.Status.WitnessRequest.SetIDs, set2) {
			errs = append(errs, fmt.Errorf("at %s %s had a witness request naming set %d", clock(w.At), record, set2))
		}
		if !equality.Semantic.DeepEqual(*first, w.EO.Spec) {
			errs = append(errs, fmt.Errorf("at %s %s's spec changed", clock(w.At), record))
		}
	}
	if first == nil {
		return fmt.Errorf("the watch has no version of %s: %w", record, ErrVoid)
	}
	return errors.Join(errs...)
}

// unix is the time of sec, Unix seconds to the microsecond.
func unix(sec float64) time.Time { return time.UnixMicro(int64(sec * 1e6)).UTC() }
