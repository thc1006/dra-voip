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
	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/labctl"
)

const fenceUsage = `usage: g0run fence -vm VM -witness VM -after D -for D -out DIR -state DIR [-run-id ID] [-lock-fd N]
       g0run fence -vm VM -witness VM -after D -for D -dry-run

fence records the events of every lab domain for D (-for), proven by
marks on the witness VM, which must keep running, and fences worker VM
with virsh destroy D (-after) after the start. Then it checks the
record: the worker stops as Destroyed once, not before the destroy, and
does not start or resume again. The record goes to DIR/lab/
domain-events.txt and the fence, when the worker stopped and the check
to DIR/fence.json. SIGINT ends the wait early. It takes the lab lock,
or with -lock-fd the one its parent holds on fd N. With -dry-run it
prints the virsh commands and runs none.
Exit status: 0 when the record proves the fence, 1 otherwise, 2 for a
usage error.`

// domainsWatch is a g0b.DomainsWatch; tests replace watchDomains and
// destroy.
type domainsWatch interface {
	Stop(context.Context) (g0b.EventLog, g0b.MonitorRecord)
}

var (
	watchDomains = func(ctx context.Context, d g0b.Deps, runID, dir, witness string) (domainsWatch, error) {
		return g0b.WatchDomains(ctx, d, runID, dir, witness)
	}
	destroy = g0b.Destroy
)

// fenceRecord is fence.json.
type fenceRecord struct {
	Fence   faults.Fence      `json:"fence"`
	Stopped time.Time         `json:"stopped,omitzero"`
	Check   string            `json:"check,omitempty"`
	Watch   g0b.MonitorRecord `json:"watch"`
}

func fenceMain(args []string, stdout, stderr io.Writer) int {
	warn := func(err error) { _, _ = fmt.Fprintf(stderr, "g0run fence: %v\n", err) }
	f := flag.NewFlagSet("fence", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	vm, witness, out, state, runID := f.String("vm", "", ""), f.String("witness", "", ""), f.String("out", "", ""), f.String("state", "", ""), f.String("run-id", "", "")
	after, total := f.Duration("after", 0, ""), f.Duration("for", 0, "")
	dry, lockFD := f.Bool("dry-run", false, ""), f.Int("lock-fd", -1, "")
	err := f.Parse(args)
	switch {
	case err != nil:
	case *vm == "" || *witness == "" || *vm == *witness || f.NArg() > 0:
		err = errors.New("needs -vm and -witness, two VMs")
	case *after <= 0 || *total <= *after:
		err = errors.New("needs 0 < -after < -for")
	case !*dry && (*out == "" || *state == ""):
		err = errors.New("needs -out and -state")
	}
	if err != nil {
		warn(fmt.Errorf("%w\n%s", err, fenceUsage))
		return 2
	}
	if *dry {
		virsh := "env LC_ALL=C virsh -c qemu:///system "
		_, err = fmt.Fprintf(stdout, "+0s %sevent --all --loop --timestamp\n+0s %smetadata %s --live --uri %s ...\n+%v %sdestroy %s\n+%v %smetadata %s --live --uri %s/end ...\n",
			virsh, virsh, lab.DomainName(*witness), g0b.MonitorURI, *after, virsh, lab.DomainName(*vm), *total, virsh, lab.DomainName(*witness), g0b.MonitorURI)
		if err != nil {
			warn(err)
			return 1
		}
		return 0
	}
	if err := runFence(*state, *lockFD, *out, *runID, *vm, *witness, *after, *total); err != nil {
		warn(err)
		return 1
	}
	return 0
}

// runFence records and fences under the lab lock, and writes fence.json.
func runFence(state string, lockFD int, out, runID, vm, witness string, after, total time.Duration) error {
	state, err := filepath.Abs(state)
	if err != nil {
		return err
	}
	var lock *os.File
	if lockFD >= 0 {
		lock, err = labctl.InheritedLock(lockFD)
	} else {
		lock, err = labctl.Lock("g0run fence", state)
	}
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if runID == "" {
		runID = newRunID()
	}
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sig)
	ctx, stop := cancelOnSignals(context.Background(), sig)
	defer stop()
	d := labDeps(state)
	w, err := watchDomains(ctx, d, runID, out, witness)
	if err != nil {
		return err
	}
	t0 := d.Now()
	rec := fenceRecord{Fence: faults.Fence{Domain: lab.DomainName(vm)}}
	err = d.Sleep(ctx, after)
	if err == nil {
		rec.Fence.Start, rec.Fence.End, err = destroy(ctx, d, vm)
	}
	if err == nil {
		_ = d.Sleep(ctx, t0.Add(total).Sub(d.Now())) // SIGINT ends the wait
	}
	sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	l, watch := w.Stop(sctx)
	rec.Watch = watch
	stopped, cerr := faults.CheckFence(l, rec.Fence)
	// A watch that did not end as asked may have missed a later start.
	if cerr == nil && watch.End != g0b.EndStopped {
		cerr = fmt.Errorf("the watch of the lab domains ended %s, not %s", watch.End, g0b.EndStopped)
	}
	rec.Stopped = stopped
	if cerr != nil {
		rec.Check = cerr.Error()
	}
	b, jerr := json.MarshalIndent(rec, "", "  ")
	if jerr == nil {
		jerr = os.WriteFile(filepath.Join(out, "fence.json"), append(b, '\n'), 0o644)
	}
	return errors.Join(err, cerr, jerr)
}
