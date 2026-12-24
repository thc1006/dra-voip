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
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	mediacapture "github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/faults"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/labctl"
)

// runPair is a seam for tests.
var runPair = g0b.RunPair

const labPairUsage = `usage: g0run lab-pair -g2 G2DIR -state DIR -out DIR [-caller ua-a] [-callee ua-b] [-duration 20s] -hold DURATION [-talk DURATION] [-later N] [-lock-fd N] [-run-id ID]

lab-pair has UA -caller call UA -callee, pjsua both, on the lab whose
chart G2DIR describes, as g0run lab -g2 reads it. The caller hangs up
after -duration. A callee that no BYE reaches, as under g0run faults
-cut, keeps sending until -hold, when both UAs end. With -talk the UAs'
VAD is on and their tone stops after that time. With -later, ua-c then
calls ua-d for 5 s, every 8 s, until a call gets the relay port that
-callee sends to, or N times; G2DIR must have exactly one relay. The -out
DIR gets the UAs' outputs and the captures of the media bridge and of each
VM's tap. The run has no gates and no verdict, and it touches no nftables
table, so g0run faults can run beside it. It takes the lab lock, or with
-lock-fd the one its parent holds on fd N.
Exit status: 0 when both UAs and the captures ended well, 1 when not,
2 for a usage error.`

func labPairMain(args []string, stderr io.Writer) int {
	warn := func(err error) { _, _ = fmt.Fprintf(stderr, "g0run lab-pair: %v\n", err) }
	f := flag.NewFlagSet("lab-pair", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	g2, state, out := f.String("g2", "", ""), f.String("state", "", ""), f.String("out", "", "")
	runID, lockFD := f.String("run-id", newRunID(), ""), f.Int("lock-fd", -1, "")
	p := g0b.Pair{}
	f.StringVar(&p.Caller, "caller", "ua-a", "")
	f.StringVar(&p.Callee, "callee", "ua-b", "")
	f.DurationVar(&p.Duration, "duration", 20*time.Second, "")
	f.DurationVar(&p.Hold, "hold", 0, "")
	f.DurationVar(&p.Talk, "talk", 0, "")
	later := f.Int("later", 0, "")
	err := f.Parse(args)
	f.Visit(func(fl *flag.Flag) { p.VAD = p.VAD || fl.Name == "talk" })
	switch {
	case err != nil:
	case *g2 == "" || *state == "" || *out == "" || p.Hold == 0:
		err = errors.New("-g2, -state, -out and -hold are needed")
	case p.Talk < 0:
		err = fmt.Errorf("-talk %v is under zero", p.Talk)
	case *later < 0:
		err = fmt.Errorf("-later %d is under zero", *later)
	case !lab.RunIDForm.MatchString(*runID):
		err = fmt.Errorf("run ID %q is not of the form 20060102T150405Z-abcd", *runID)
	case f.NArg() > 0:
		err = fmt.Errorf("unexpected %q", f.Args())
	}
	if err != nil {
		warn(fmt.Errorf("%w\n%s", err, labPairUsage))
		return 2
	}
	syscall.Umask(0o077)
	if err := labPair(p, *later, *g2, *state, *out, *runID, *lockFD); err != nil {
		warn(err)
		return 1
	}
	return 0
}

func labPair(p g0b.Pair, later int, g2, state, out, runID string, lockFD int) error {
	// The ssh key under the state must be an absolute path.
	state, err := filepath.Abs(state)
	if err != nil {
		return err
	}
	dir, err := filepath.Abs(out)
	if err != nil {
		return err
	}
	var lock *os.File
	if lockFD >= 0 {
		lock, err = labctl.InheritedLock(lockFD)
	} else {
		lock, err = labctl.Lock("g0run lab-pair", state)
	}
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }() // never unlocked: an inherited lock is the parent's too
	d := labDeps(state)
	if d.Topology, err = g2Topology(g2, d.Topology); err != nil {
		return err
	}
	if later > 0 {
		if len(d.Topology.Relays) != 1 {
			return fmt.Errorf("%s has %d relays, and -later needs one", g2, len(d.Topology.Relays))
		}
		callee, err := d.Topology.UA(p.Callee)
		if err != nil {
			return err
		}
		old, relay := netip.AddrPortFrom(callee.IP, callee.RTPPort), d.Topology.Relays[0]
		p.Later = &g0b.LaterCalls{Call: g0a.Call{Caller: "ua-c", Callee: "ua-d", Duration: 5 * time.Second}, Max: later,
			Done: func(pcap string) (bool, error) {
				udps, _, err := mediacapture.ReadUDP(pcap)
				return err == nil && faults.PortReuse(udps, relay, old, nil).Reuse != nil, err
			}}
	}
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sig)
	ctx, stop := cancelOnSignals(context.Background(), sig)
	defer stop()
	return runPair(ctx, d, dir, runID, p)
}
