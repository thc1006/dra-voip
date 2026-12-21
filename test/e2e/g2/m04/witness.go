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

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Watched is a version of an EndpointOwnership that a watch got at At.
type Watched struct {
	At time.Time
	EO v1alpha1.EndpointOwnership
}

// ReadWatch reads b's lines, each a watch event of an EndpointOwnership
// and "at", when the driver got it in Unix seconds.
func ReadWatch(b []byte) ([]Watched, error) {
	var out []Watched
	for i, l := range slices.Collect(bytes.Lines(b)) {
		var line struct {
			At    float64
			Event struct{ Object v1alpha1.EndpointOwnership }
		}
		if err := json.Unmarshal(l, &line); err != nil {
			return nil, fmt.Errorf("watch line %d: %w", i+1, err)
		}
		out = append(out, Watched{unix(line.At), line.Event.Object})
	}
	return out, nil
}

// Witness returns an error unless the witness request of block 2's
// addition, lastRequest's, got its answer: from Kamailio, with set2
// closed, call A's dialog counted on set1 under claim and epoch, and no
// dialog on set1 under another claim or epoch. An empty watch is void.
func Witness(watch []Watched, set1, set2 int32, claim, epoch string) error {
	if len(watch) == 0 {
		return fmt.Errorf("the watch of the records is empty: %w", ErrVoid)
	}
	nonce := lastRequest(watch, set2)
	if nonce == "" {
		return fmt.Errorf("no witness request named set %d and was answered before its record's generation advanced", set2)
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
	if !counted {
		errs = append(errs, fmt.Errorf("witness %s counts no dialog on set %d under claim %s epoch %s", nonce, set1, claim, epoch))
	}
	return errors.Join(errs...)
}

// lastRequest returns the nonce of the witness request that block 2's
// addition used, by the watch's order alone: the last request naming set
// before its record's generation first advances after such a request,
// which the node's commit of the addition does, if its answer came by
// then; or "".
func lastRequest(watch []Watched, set int32) string {
	gen := map[string]int64{}
	record, asked, answered := "", "", ""
	for _, w := range watch {
		s, name := w.EO.Status, w.EO.Name
		if g, ok := gen[name]; ok && name == record && s.Generation > g {
			if answered == asked {
				return asked
			}
			return ""
		}
		gen[name] = s.Generation
		if slices.Contains(s.WitnessRequest.SetIDs, set) {
			record, asked = name, s.WitnessRequest.Nonce
		}
		if name == record && s.Witness.Nonce == asked {
			answered = asked
		}
	}
	return ""
}

// NotHeld returns an error if, from from to to, nodeLog, a dra-voip-node's
// log, has a periodic round that failed on dialogs on block1 or set1, or
// if quarantines name block1 or block2.
func NotHeld(nodeLog []byte, from, to time.Time, block1, block2 string, set1 int32, quarantines []v1alpha1.BlockQuarantine) error {
	var errs []error
	onSet := regexp.MustCompile(fmt.Sprintf(`dialogs .*\bon set %d\b`, set1))
	// A line of the log, an event under load, can pass bufio.Scanner's limit.
	for b := range bytes.Lines(nodeLog) {
		l := strings.TrimSuffix(string(b), "\n")
		if len(l) < 19 || !strings.Contains(l, "periodic round failed") {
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
	for _, q := range quarantines {
		if q.Spec.Block == block1 || q.Spec.Block == block2 {
			errs = append(errs, fmt.Errorf("BlockQuarantine %s names block %s", q.Name, q.Spec.Block))
		}
	}
	return errors.Join(errs...)
}

// unix is the time of sec, Unix seconds to the microsecond.
func unix(sec float64) time.Time { return time.UnixMicro(int64(sec * 1e6)).UTC() }
