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
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/load"
)

// LoadRate is the load variant's rate of new calls on block 1's set.
const LoadRate = 30

// Loaded returns an error wrapping ErrVoid unless offers, relay-1's ok
// first offers of the load calls per Unix second, reached LoadRate in
// every second from the one of add to the one of av: the load ran
// through the whole step.
func Loaded(offers map[int64]int, add, av time.Time) error {
	for s := add.Unix(); s <= av.Unix(); s++ {
		if offers[s] < LoadRate {
			return fmt.Errorf("%d load calls in the second from %s, want %d: %w", offers[s], clock(time.Unix(s, 0)), LoadRate, ErrVoid)
		}
	}
	return nil
}

// ReadIn returns an error unless the witness request of block 2's
// addition, lastRequest's for set2, first appeared in watch no more than
// reconcile.WitnessAge before av, when block 2 became Available: the
// executor's read and the relaxation finished within the age a witness
// may have.
func ReadIn(watch []Watched, av time.Time, set2 int32) error {
	nonce := lastRequest(watch, set2)
	i := slices.IndexFunc(watch, func(w Watched) bool { return nonce != "" && w.EO.Status.WitnessRequest.Nonce == nonce })
	if i < 0 {
		return fmt.Errorf("no witness request named set %d and was answered before its record's generation advanced", set2)
	}
	if d := av.Sub(watch[i].At); d > reconcile.WitnessAge {
		return fmt.Errorf("witness request %s appeared at %s, %v before block 2 became Available, over %v",
			nonce, clock(watch[i].At), d, reconcile.WitnessAge)
	}
	return nil
}

// JudgeLoad judges a run of the load variant in dir: the main variant's
// verdict, as Judge gives it, with the checks m04-load-rate, void when the
// load fell short, and m04-read, left out when Placed fails. The load
// calls' Call-IDs start with the prefix in load/prefix.txt.
func JudgeLoad(dir string) (Result, []string) {
	result, reasons := Judge(dir)
	if result == Invalid && len(reasons) > 0 && strings.HasPrefix(reasons[0], "setup: ") {
		return result, reasons
	}
	var main error
	switch result {
	case Fail:
		main = errors.New(strings.Join(reasons, "; "))
	case Invalid:
		// A void check's reason ends with ErrVoid's text already, the
		// precondition's does not.
		main = fmt.Errorf("%s: %w", strings.TrimSuffix(strings.Join(reasons, "; "), ": "+ErrVoid.Error()), ErrVoid)
	}
	// Judge has read these without an error, or the run fails already.
	r, _ := Read(dir)
	block1, _ := g2.BlockOf(r.Inventory, r.Relay)
	prefix, perr := os.ReadFile(filepath.Join(dir, "load", "prefix.txt"))
	log, lerr := os.ReadFile(filepath.Join(dir, "summary", "relay-relay-1.log"))
	offers, oerr := load.Offers(r.Journal, string(log), string(bytes.TrimSpace(prefix)))
	watch, werr := readWith(ReadWatch, dir, "eo-watch.jsonl")
	var after v1alpha1.EndpointOwnershipList
	avErr := errors.Join(r.EventsErr, g2.ReadJSON(dir, "after/endpointownerships.json", &after))
	block2 := nextOf(after.Items, block1.Name)
	av, _ := r.Available(block2.Name)
	rateErr := errors.Join(avErr, cmp.Or(errors.Join(r.Cut, perr, lerr), oerr))
	return Verdict(nil, []Check{
		{"m04", main},
		check("m04-load-rate", nil, rateErr, func() error { return Loaded(offers, r.Add, av) }),
		check("m04-read", r.Placed(), avErr, func() error { return cmp.Or(ReadIn(watch, av, block2.KamailioSetID), void(werr)) }),
	})
}
