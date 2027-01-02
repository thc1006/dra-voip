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
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// GuideCommand is a command that o01lib.sh ran, as docs/operations.md has
// it in Guide and as it ran in Command. Listed says that the guide has it.
type GuideCommand struct {
	At, End        float64
	Guide, Command string
	Listed         bool
	RC             *int
	Output, Stderr string
}

// The guide's commands that a maintenance follows, as they begin, before
// and after what the node was drained for.
var (
	drainSteps = []string{
		"kubectl cordon ", "kubectl get node ", "dra-voip-plan drain -node ", "kubectl get relayepochs ", "kubectl get pods -A ",
		"kubectl get resourceslices ", "kubectl drain ",
	}
	uncordonSteps = []string{
		"kubectl get pods -n dra-voip-system ", "kubectl get resourceslices ", "kubectl get blockquarantines ",
		"kubectl get relaydrains ", "kubectl delete relaydrain ", "kubectl uncordon ",
	}
)

const (
	countersStep = "kubectl get endpointownership <record> -o json | nftrules "
	accessStep   = "kubectl get endpointownership <record> -o json |\n  nftrules -node <node> -access "
	// hostStep is the step that the driver runs on the node's host.
	hostStep = "ip -4 -o addr show\n"
)

// retireSteps retire a block and add another.
var retireSteps = []string{
	"dra-voip-plan retire ", "kubectl get endpointownership <record> -o json | jq ", "kubectl get resourceslices ",
	"dra-voip-plan retire ", hostStep, "dra-voip-plan plan ", "dra-voip-plan add-block ", countersStep, accessStep, "kubectl get resourceslices ",
}

// relaySteps end the relays of a node and wait for its blocks.
var relaySteps = drainSteps[:len(drainSteps)-1]

// guideSteps has the steps that a run of each variant of O01 follows, in
// the guide's order; the access rules come before the first relay.
var guideSteps = map[string][]string{
	"maintenance": slices.Concat([]string{accessStep}, drainSteps, uncordonSteps),
	"reboot":      slices.Concat([]string{accessStep}, drainSteps, []string{countersStep, accessStep}, uncordonSteps),
	"kamailio": slices.Concat([]string{accessStep, accessStep}, relaySteps, relaySteps,
		[]string{"kubectl get controlterm kamailio-0 ", "kubectl delete pod ", "kubectl drain "}, uncordonSteps,
		[]string{"kubectl get controlterm kamailio-0 ", "kubectl get controlterms ", "kubectl get relayepochs "}, uncordonSteps),
	"retire": slices.Concat([]string{accessStep, "kubectl delete pod "}, retireSteps),
	"unregistered": slices.Concat([]string{accessStep, "kubectl cordon ", "kubectl get node ", "kubectl get pods -A ", "kubectl delete pod ",
		"kubectl get relayepochs ", "kubectl get pods -A ", "kubectl get resourceslices "}, retireSteps,
		[]string{"kubectl drain ", "kubectl get pods -n dra-voip-system ", "kubectl get resourceslices ", "kubectl get blockquarantines ",
			"kubectl get relaydrains ", "kubectl uncordon "}),
}

// readRecords decodes the JSON objects of dir's file name. One that was cut
// is an error beside the objects before it.
func readRecords[T any](dir, name string) ([]T, error) {
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []T
	d := json.NewDecoder(bufio.NewReader(f))
	for d.More() {
		var v T
		if err := d.Decode(&v); err != nil {
			return out, fmt.Errorf("%s: %w", name, err)
		}
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s is empty", name)
	}
	return out, nil
}

// GuideWorks judges o01-guide: cmds has steps in their order, the last run
// of each command of the guide succeeded, and the cluster got to each state
// that the guide has its reader wait for, unless unmet names one. A lost
// connection to the node's host is not the guide's failure.
func GuideWorks(cmds []GuideCommand, steps, unmet []string, err error) g1.Observation {
	fails, voids := unmet, []string(nil)
	last := map[string]GuideCommand{}
	var order []string
	for _, c := range cmds {
		if _, ok := last[c.Command]; !ok {
			order = append(order, c.Command)
		}
		last[c.Command] = c
		if len(steps) > 0 && strings.HasPrefix(c.Guide, steps[0]) {
			steps = steps[1:]
		}
	}
	if len(steps) > 0 {
		voids = append(voids, fmt.Sprintf("no record of step %q in its place", steps[0]))
	}
	for _, name := range order {
		c := last[name]
		switch {
		case c.RC == nil:
			voids = append(voids, fmt.Sprintf("the record of %q has no status", c.Command))
		case *c.RC == 255 && strings.HasPrefix(c.Guide, hostStep): // ssh's own status
			voids = append(voids, fmt.Sprintf("ssh did not run %q: %s", c.Command, strings.TrimSpace(c.Stderr)))
		case *c.RC != 0:
			fails = append(fails, fmt.Sprintf("%q ended with status %d: %s", c.Command, *c.RC, strings.TrimSpace(c.Stderr)))
		}
		if !c.Listed {
			voids = append(voids, fmt.Sprintf("the guide does not have %q", c.Guide))
		}
	}
	if err != nil {
		voids = append(voids, err.Error())
	}
	return g1.NewObservation("o01-guide", fails, voids)
}

// guideWorks is GuideWorks of the commands and unmet states in dir, the
// directory of its variant.
func guideWorks(dir string) g1.Observation {
	cmds, err := readRecords[GuideCommand](dir, "commands.jsonl")
	var unmet []string
	b, uerr := os.ReadFile(filepath.Join(dir, "unmet.txt"))
	if uerr != nil && !errors.Is(uerr, fs.ErrNotExist) {
		err = errors.Join(err, uerr)
	}
	for l := range strings.Lines(string(b)) {
		unmet = append(unmet, strings.TrimSpace(l))
	}
	return GuideWorks(cmds, guideSteps[filepath.Base(dir)], unmet, err)
}
