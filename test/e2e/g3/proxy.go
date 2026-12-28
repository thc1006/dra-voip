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

package g3

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// proxyCalls are the calls of a run of PROXY, by which UA ends them.
var proxyCalls = []string{"caller-bye", "callee-bye"}

// Proxy judges a run of the case PROXY by the variant its directory is
// named for: relay-1's block, after two calls whose caller is behind a SIP
// proxy, is Available again if the UA list declares the proxy, and else
// Quarantined at its cleaning deadline.
func Proxy(dir string) ([]g1.Observation, error) {
	declared := filepath.Base(dir) == "declared"
	b, err := os.ReadFile(filepath.Join(dir, "block"))
	if err != nil {
		return nil, err
	}
	log, err := os.ReadFile(filepath.Join(dir, "node-worker-a.log"))
	if err != nil {
		return nil, err
	}
	block := strings.TrimSpace(string(b))
	end, cut := cleanedTo(log, block)
	relayed, voids := proxied(dir)
	switch end {
	case "":
		if err := errors.Join(cut, g1.LogCut(log)); err != nil {
			voids = append(voids, err.Error())
		}
	case "Quarantined":
		if !declared {
			voids = append(voids, unmarked(dir)...)
		}
		if err := atDeadline(dir, block); err != nil {
			voids = append(voids, err.Error())
		}
	}
	var fails []string
	switch {
	case end == "" && len(voids) == 0:
		fails = append(fails, block+" was neither Available nor Quarantined")
	case declared && end == "Quarantined" && len(voids) == 0:
		fails = append(fails, block+" was Quarantined after two calls through a declared proxy")
	case !declared && end == "Available" && relayed > 0:
		fails = append(fails, fmt.Sprintf("%s was Available after %d calls through an undeclared proxy", block, relayed))
	}
	return []g1.Observation{g1.NewObservation("proxy-block-end", fails, voids)}, nil
}

// cleanedTo is where block went after it was in Cleaning, Available or
// Quarantined, by dra-voip-node's log, or "" while it did not, and why
// the log could not be read to its end.
func cleanedTo(log []byte, block string) (string, error) {
	record, err := g1.ReadEvents(bytes.NewReader(log))
	cleaning := false
	for _, e := range record {
		var d struct{ Block, From, To string }
		if e.Kind != "block-state" || json.Unmarshal(e.Data, &d) != nil || d.Block != block {
			continue
		}
		cleaning = cleaning || d.To == "Cleaning" || d.From == "Cleaning"
		if cleaning && (d.To == "Available" || d.To == "Quarantined") {
			return d.To, err
		}
	}
	return "", err
}

// proxied counts the calls of dir whose INVITE and BYE the proxy relayed,
// and says why a call did not go through it or end well.
func proxied(dir string) (int, []string) {
	n, voids := 0, []string(nil)
	log, err := os.ReadFile(filepath.Join(dir, "proxy.log"))
	if err != nil {
		voids = append(voids, err.Error())
	}
	for _, call := range proxyCalls {
		for _, ua := range []string{"ua-a", "ua-b"} {
			b, err := os.ReadFile(filepath.Join(dir, call, ua, "exit-status"))
			if err == nil && string(b) != "0\n" {
				err = fmt.Errorf("%s of %s exited with %q", ua, call, b)
			}
			if err != nil {
				voids = append(voids, err.Error())
			}
		}
		id, err := callID(filepath.Join(dir, call, "ua-a", "steps.jsonl"))
		if err != nil {
			voids = append(voids, err.Error())
			continue
		}
		relays := func(method string) bool {
			return slices.ContainsFunc(strings.Split(string(log), "\n"), func(l string) bool {
				return strings.HasSuffix(l, "PROXY-RELAY method="+method+" ci="+id)
			})
		}
		if !relays("INVITE") || !relays("BYE") {
			voids = append(voids, "proxy.log lacks the INVITE or the BYE of "+call)
			continue
		}
		n++
	}
	return n, voids
}

// unmarked says for which calls of dir Kamailio did not log that an
// undeclared intermediary is on the caller's side.
func unmarked(dir string) []string {
	log, err := os.ReadFile(filepath.Join(dir, "kamailio.log"))
	if err != nil {
		return []string{err.Error()}
	}
	var voids []string
	for _, call := range proxyCalls {
		id, err := callID(filepath.Join(dir, call, "ua-a", "steps.jsonl"))
		if err != nil {
			continue // proxied names it
		}
		if !slices.ContainsFunc(strings.Split(string(log), "\n"), func(l string) bool {
			return strings.Contains(l, "G4-UNDECLARED-INTERMEDIARY side=c ") && strings.HasSuffix(l, " ci="+id)
		}) {
			voids = append(voids, "kamailio.log lacks the G4-UNDECLARED-INTERMEDIARY of "+call)
		}
	}
	return voids
}

// callID is the Call-ID of the first step in a scripted UA's steps.jsonl.
func callID(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var s struct{ CallID string }
	if err := json.NewDecoder(bytes.NewReader(b)).Decode(&s); err != nil || s.CallID == "" {
		return "", errors.Join(fmt.Errorf("%s has no Call-ID", path), err)
	}
	return s.CallID, nil
}

// atDeadline returns an error unless dir has block's BlockQuarantine of
// worker-a, for its cleaning deadline.
func atDeadline(dir, block string) error {
	var l v1alpha1.BlockQuarantineList
	if err := readJSON(filepath.Join(dir, "blockquarantines.json"), &l); err != nil {
		return err
	}
	for _, q := range l.Items {
		if q.Spec.Node == "worker-a" && q.Spec.Block == block {
			if q.Spec.Reason != "CleaningDeadline" {
				return fmt.Errorf("%s was quarantined for %s", block, q.Spec.Reason)
			}
			return nil
		}
	}
	return fmt.Errorf("blockquarantines.json lacks %s", block)
}
