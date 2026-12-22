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

package x04

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
)

// Route judges x04-route from the gate journals in dir: each relay that
// claims.json names by its call journaled that call, whose Call-ID is in
// ua/CALL-caller/steps.jsonl, and no other. An offer that a gate refused
// is not in its journal, so a call sent to a wrong gate and refused there
// does not show. A journal that is missing or damaged, or a steps.jsonl
// that does not parse, voids it; only claims.json is needed to judge at
// all.
func Route(dir string) (g1.Observation, error) {
	var claims map[string]string
	if err := g2.ReadJSON(dir, "claims.json", &claims); err != nil {
		return g1.Observation{}, err
	}
	var fails, voids []string
	for _, name := range slices.Sorted(maps.Keys(claims)) {
		call, err := callID(dir, name)
		if err != nil {
			voids = append(voids, fmt.Sprintf("call %s: %v", name, err))
			continue
		}
		records, err := journal.Records(filepath.Join(dir, "journal-worker-a-"+claims[name]+".ng.journal"))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			voids = append(voids, fmt.Sprintf("no journal of relay %s", name))
			continue
		case err != nil:
			voids = append(voids, fmt.Sprintf("relay %s: %v", name, err))
			continue
		}
		f, v := ownCall(records, call)
		for _, r := range f {
			fails = append(fails, "relay "+name+": "+r)
		}
		for _, r := range v {
			voids = append(voids, "relay "+name+": "+r)
		}
	}
	return g1.NewObservation("x04-route", fails, voids), nil
}

// callID returns the Call-ID of call name's INVITE, or "" when name
// placed no call.
func callID(dir, name string) (string, error) {
	f, err := os.Open(filepath.Join(dir, "ua", name+"-caller", "steps.jsonl"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }() // read-only
	for d := json.NewDecoder(f); d.More(); {
		var s struct{ ID, CallID string }
		if err := d.Decode(&s); err != nil {
			return "", fmt.Errorf("steps.jsonl: %w", err)
		}
		if s.ID == "invite" {
			return s.CallID, nil
		}
	}
	return "", nil
}
