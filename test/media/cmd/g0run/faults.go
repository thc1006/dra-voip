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

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/test/media/faults"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/labctl"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const faultsUsage = `usage: g0run faults -plan FILE -out DIR [-start TIME] -state DIR [-lock-fd N]
       g0run faults -plan FILE -out DIR -dry-run
       g0run faults -cut UA -off DURATION [-media]

faults injects the steps of plan FILE on the lab bridge of the current
build in the state directory DIR, each at its time after TIME, an RFC
3339 time, or now. A step drops what its match selects from its on time
and only counts it from its off time, which every step needs. FILE is JSON:

  {"steps": [{"id": "bye-b", "kind": "sip-drop", "match": "...", "on": "0s", "off": "95s"}]}

The records of the drops and releases go to DIR/injections/faults.json
and nftclock's readings beside it. In the end the build's lab table is
loaded again, which drops the steps' rules. It takes the lab lock, or
with -lock-fd the one its parent holds on fd N. With -dry-run it loads
nothing and does not wait: it prints each nft command after its time,
each checked as a lab injection. Without -dry-run it refuses a state
directory without a current build.

With -cut it prints a plan that cuts UA of the lab off from the start
until DURATION: it drops the BYEs between Kamailio and the UA, both ways,
and with -media also the RTP and RTCP that the UA sends. The drops cannot
tell calls apart, so give the UA one call at a time.
Exit status: 0 when nft took every step, 1 otherwise, 2 for a usage error.
After exit 1, as after SIGINT, faults.json holds only what was done until
then: a drop may have no release, and later steps are missing.`

// plan is a plan file; its times are Go durations.
type plan struct {
	Steps []planStep `json:"steps"`
}

type planStep struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Match string `json:"match"`
	On    string `json:"on"`
	Off   string `json:"off"`
}

// printCut writes the plan that cuts ua off until off.
func printCut(stdout io.Writer, ua string, media bool, off time.Duration) error {
	steps, err := faults.CutUA(topology.G0b(), lab.G0b(), ua, media, off)
	if err != nil {
		return err
	}
	var p plan
	for _, s := range steps {
		p.Steps = append(p.Steps, planStep{ID: s.ID, Kind: string(s.Kind), Match: s.Match, On: s.On.String(), Off: s.Off.String()})
	}
	return json.NewEncoder(stdout).Encode(p)
}

// injectOnHost is a seam for tests.
var injectOnHost = g0b.InjectOnHost

func faultsMain(args []string, stdout, stderr io.Writer) int {
	warn := func(err error) { _, _ = fmt.Fprintf(stderr, "g0run faults: %v\n", err) }
	f := flag.NewFlagSet("faults", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	file, out, state, start := f.String("plan", "", ""), f.String("out", "", ""), f.String("state", "", ""), f.String("start", "", "")
	dry, lockFD := f.Bool("dry-run", false, ""), f.Int("lock-fd", -1, "")
	cut, media, off := f.String("cut", "", ""), f.Bool("media", false, ""), f.Duration("off", 0, "")
	err := f.Parse(args)
	if err == nil && (*cut != "" || *media || *off != 0) {
		if *cut == "" || *off <= 0 || f.NArg() > 0 || *file+*out+*state+*start != "" || *dry || *lockFD >= 0 {
			warn(fmt.Errorf("-cut needs -off above 0 and takes only -media beside it\n%s", faultsUsage))
			return 2
		}
		if err := printCut(stdout, *cut, *media, *off); err != nil {
			warn(err)
			return 1
		}
		return 0
	}
	steps, perr := readPlan(*file)
	at := time.Now()
	if *start != "" && err == nil {
		at, err = time.Parse(time.RFC3339Nano, *start)
	}
	err = errors.Join(err, perr)
	if err == nil && (*out == "" || f.NArg() > 0 || !*dry && *state == "") {
		err = errors.New("needs -plan, -out and, without -dry-run, -state")
	}
	if err != nil {
		warn(fmt.Errorf("%w\n%s", err, faultsUsage))
		return 2
	}
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sig)
	ctx, stop := cancelOnSignals(context.Background(), sig)
	defer stop()
	var ins []runjson.Injection
	if *dry {
		ins, err = faults.DryRun(ctx, *out, steps, stdout)
	} else {
		ins, err = injectFaults(ctx, *state, *lockFD, *out, at, steps)
	}
	// The records are kept also when the run failed, as after a signal.
	if err == nil || len(ins) > 0 {
		b, werr := json.MarshalIndent(ins, "", "  ")
		if werr == nil {
			werr = os.MkdirAll(filepath.Join(*out, "injections"), 0o755)
		}
		if werr == nil {
			werr = os.WriteFile(filepath.Join(*out, "injections", "faults.json"), append(b, '\n'), 0o644)
		}
		err = errors.Join(err, werr)
	}
	for _, in := range ins {
		if !in.Observed {
			err = errors.Join(err, fmt.Errorf("%s: not observed: %s", in.ID, in.NotObservedReason))
		}
	}
	if err != nil {
		warn(err)
		return 1
	}
	return 0
}

// injectFaults runs steps on the lab host under the lab lock.
func injectFaults(ctx context.Context, state string, lockFD int, out string, start time.Time, steps []faults.Step) ([]runjson.Injection, error) {
	state, err := filepath.Abs(state)
	if err != nil {
		return nil, err
	}
	var lock *os.File
	if lockFD >= 0 {
		lock, err = labctl.InheritedLock(lockFD)
	} else {
		lock, err = labctl.Lock("g0run faults", state)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = lock.Close() }()
	d := labDeps(state)
	// Without a current build no lab table is loaded again at the end,
	// and the drops would stay on the lab bridge.
	if d.Build.BuildID == "" {
		return nil, fmt.Errorf("no current lab build in %s", state)
	}
	var ins []runjson.Injection
	err = injectOnHost(ctx, d, out, func(n *g0a.NFT) error {
		var err error
		ins, err = faults.Runner{Inj: n, Now: d.Now, Sleep: d.Sleep}.Run(ctx, start, steps)
		return errors.Join(err, faults.Count(n, ins))
	})
	return ins, err
}

// readPlan reads the steps of plan file name.
func readPlan(name string) ([]faults.Step, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	// A misspelled key, as "of" for "off", would drop a step's field.
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var p plan
	err = dec.Decode(&p)
	// As json.Unmarshal, refuse anything after the plan.
	if err == nil && dec.Decode(&json.RawMessage{}) != io.EOF {
		err = errors.New("data after the plan")
	}
	if err != nil {
		return nil, fmt.Errorf("plan %s: %w", name, err)
	}
	var steps []faults.Step
	for _, s := range p.Steps {
		// The run, and with it every drop, ends after the last step: a
		// drop without an off time could end at once.
		on, err1 := time.ParseDuration(s.On)
		off, err2 := time.ParseDuration(s.Off)
		if err1 == nil && err2 == nil && off <= on {
			err2 = fmt.Errorf("off %s is not after on %s", s.Off, s.On)
		}
		if err := errors.Join(err1, err2); err != nil {
			return nil, fmt.Errorf("plan %s, step %s: %w", name, s.ID, err)
		}
		steps = append(steps, faults.Step{ID: s.ID, Kind: runjson.InjectionKind(s.Kind), Match: s.Match, On: on, Off: off})
	}
	return steps, nil
}
