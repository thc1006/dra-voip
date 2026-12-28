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

// Command labcap captures the lab's media bridge and each VM's tap on the
// lab host, as a G0b run does, and the relays' packets on their VMs, for a
// driver that places its own calls.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const usage = `usage: labcap -state LAB_STATE -out DIR [-relays FILE -ssh SSH_DIR [-netem UA,...]]

labcap starts a tcpdump on the lab's media bridge and on each VM's tap,
through the root allowlist of LAB_STATE, and writes G0b's capture files
into DIR/capture. With -relays it also captures, over ssh with the key
and known_hosts of SSH_DIR, the media, gate and backend packets of the
blocks of FILE, a list of EndpointOwnerships, on each block's VM, as
DIR/capture/relay-VM.pcap. With -netem it first puts the netem of the formal
runs on the taps of those UAs and calibrates it, about 20 s for two. Once
every capture listens it creates DIR/capture/ready.
On SIGTERM, SIGINT or SIGHUP it stops the captures, takes the netem off and
writes their records, the netem's into DIR/lab/netem.
Exit status: 0 when every capture stopped, its record was written and any
netem came off, 1 otherwise, 2 for a usage error.`

// options are labcap's flags.
type options struct{ state, out, relays, ssh, netem string }

func main() { os.Exit(mainWith(labCapture)) }

// mainWith runs labcap with capt until SIGTERM, SIGINT or SIGHUP; a lost
// ssh session sends SIGHUP.
func mainWith(capt func(context.Context, options) error) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stop()
	return run(ctx, os.Args[1:], os.Stderr, capt)
}

// run calls capt with the flags' values. Only main passes labCapture, so
// tests never reach sudo or tcpdump.
func run(ctx context.Context, args []string, stderr io.Writer, capt func(context.Context, options) error) int {
	fs := flag.NewFlagSet("labcap", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var o options
	fs.StringVar(&o.state, "state", "", "")
	fs.StringVar(&o.out, "out", "", "")
	fs.StringVar(&o.relays, "relays", "", "")
	fs.StringVar(&o.ssh, "ssh", "", "")
	fs.StringVar(&o.netem, "netem", "", "")
	if fs.Parse(args) != nil || fs.NArg() > 0 || o.state == "" || o.out == "" || (o.relays == "") != (o.ssh == "") || o.netem != "" && o.ssh == "" {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	if err := capt(ctx, o); err != nil {
		_, _ = fmt.Fprintf(stderr, "labcap: %v\n", err)
		return 1
	}
	return 0
}

// labCapture captures the lab of the state directory o.state into o.out.
func labCapture(ctx context.Context, o options) (err error) {
	e := lab.LocalExec()
	host := func(ctx context.Context, argv ...string) ([]byte, error) {
		stdout, _, err := e(ctx, argv, nil)
		return stdout, err
	}
	var more []start
	d := g0b.Deps{Exec: e, Lab: lab.G0b(), Topology: topology.G0b(), StateDir: o.state, Sleep: sleep,
		SSH: lab.SSH{User: "dravoip", Key: filepath.Join(o.ssh, "id_ed25519"), KnownHosts: filepath.Join(o.ssh, "known_hosts")}}
	if o.relays != "" {
		relays, err := readRelays(o.relays)
		if err != nil {
			return err
		}
		more = append(more, func(ctx context.Context) (*g0b.Captures, error) {
			return g0b.StartRelayCaptures(ctx, d, o.out, relays, true)
		})
	}
	if o.netem != "" {
		// Before the captures, which must not have the calibration's RTP.
		stop, nerr := startNetem(ctx, d, o.out, lab.NewRunID(), strings.Split(o.netem, ",")...)
		if nerr != nil {
			return nerr
		}
		defer func() { err = errors.Join(err, stop(context.WithoutCancel(ctx))) }()
	}
	return capture(ctx, g0b.HostTcpdump(o.state), host, lab.G0b(), o.out, more...)
}

// startNetem is g0b.StartUANetem; tests replace it.
var startNetem = g0b.StartUANetem

// sleep waits for d or until ctx ends.
func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// readRelays returns a relay for each block of the EndpointOwnerships in
// file.
func readRelays(file string) ([]topology.Relay, error) {
	var eos v1alpha1.EndpointOwnershipList
	b, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(b, &eos)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	var epochs []v1alpha1.RelayEpoch
	for _, eo := range eos.Items {
		for _, b := range eo.Spec.Blocks {
			epochs = append(epochs, v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{Block: b.Name}})
		}
	}
	if len(epochs) == 0 {
		return nil, fmt.Errorf("%s has no block", file)
	}
	t, err := g2.Relays(topology.G0b(), eos.Items, epochs)
	return t.Relays, err
}

// start starts more captures, each listening when it returns.
type start func(context.Context) (*g0b.Captures, error)

// capture runs l's captures, then those of more, into dir/capture, marked
// ready by the file dir/capture/ready once all listen, until ctx ends.
func capture(ctx context.Context, td g0a.Tcpdump, host func(context.Context, ...string) ([]byte, error), l lab.Lab, dir string, more ...start) error {
	ready := filepath.Join(dir, "capture", "ready")
	if err := os.MkdirAll(filepath.Dir(ready), 0o755); err != nil {
		return err
	}
	// A ready file left by an earlier run must not mark this one.
	if err := os.Remove(ready); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	cs, err := g0b.StartCaptures(ctx, td, host, l, dir)
	if err != nil {
		return err
	}
	all := []*g0b.Captures{cs}
	for _, s := range more {
		if cs, err = s(ctx); err != nil {
			break
		}
		all = append(all, cs)
	}
	if err == nil {
		err = os.WriteFile(ready, nil, 0o644)
	}
	if err == nil {
		<-ctx.Done()
	}
	// The stop reads the bridge's statistics after ctx has ended.
	for _, cs := range all {
		_, serr := cs.Stop(context.WithoutCancel(ctx))
		err = errors.Join(err, serr)
	}
	return err
}
