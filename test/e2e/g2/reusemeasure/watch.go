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
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/labctl"
)

// watcher writes the directory of a run. It reads the cluster through
// kubectl and the node's clock over ssh, and changes neither.
type watcher struct {
	target
	exec       lab.Exec
	clock      []string // argv that prints the node's boot ID and /proc/uptime
	kubeconfig string
	pause      time.Duration // between two samples
}

func watchCommand(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	fs.SetOutput(stderr)
	w := watcher{exec: lab.LocalExec(), pause: time.Second}
	fs.StringVar(&w.Node, "node", "", "the node whose block is reused")
	fs.StringVar(&w.Block, "block", "", "the block's device name")
	fs.StringVar(&w.kubeconfig, "kubeconfig", "", "the lab's kubeconfig")
	sshDir := fs.String("ssh", "", "the directory of the lab's id_ed25519 and known_hosts")
	addr := fs.String("addr", "", "the node's IP address for ssh")
	timeout := fs.Duration("timeout", 5*time.Minute, "how long to wait for the next relay")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 || w.Node == "" || w.Block == "" || w.kubeconfig == "" {
		return errUsage
	}
	host, err := netip.ParseAddr(*addr)
	if err != nil {
		return err
	}
	s := lab.SSH{User: "dravoip", Key: filepath.Join(*sshDir, "id_ed25519"), KnownHosts: filepath.Join(*sshDir, "known_hosts")}
	if w.clock, err = s.Argv(host, []string{"cat", "/proc/sys/kernel/random/boot_id", "/proc/uptime"}); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	return w.watch(ctx, fs.Arg(0), stdout, stderr)
}

// watch writes dir, which must not exist. It prints ready once the old
// relay can be deleted, and returns when the next one is a candidate. A
// sample that fails is left out, which can widen the bounds of what the
// others show.
func (w watcher) watch(ctx context.Context, dir string, stdout, stderr io.Writer) (err error) {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(w.target)
	if err != nil {
		return err
	}
	if err := labctl.CreateFile(filepath.Join(dir, "target.json"), b); err != nil {
		return err
	}
	f, err := os.Create(filepath.Join(dir, "samples.jsonl"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	enc := json.NewEncoder(f)
	var first sample
	ready := false
	for ; ; time.Sleep(w.pause) {
		if ctx.Err() != nil {
			return fmt.Errorf("the next relay is no candidate yet: %w", ctx.Err())
		}
		s, err := w.sample(ctx)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "reusemeasure: no sample:", err)
			continue
		}
		if !ready {
			if _, err := w.holder(s); err != nil {
				_, _ = fmt.Fprintln(stderr, "reusemeasure: not ready:", err)
				continue
			}
			first, ready = s, true
			_, _ = fmt.Fprintln(stdout, "ready")
		}
		if err := enc.Encode(s); err != nil {
			return err
		}
		if next, ok, err := w.successor(first, s); err != nil || ok && s.candidate(next) {
			return err
		}
	}
}

// sample reads the cluster once.
func (w watcher) sample(ctx context.Context) (s sample, err error) {
	if err := w.get(ctx, &s.Epochs, "relayepochs"); err != nil {
		return s, err
	}
	if s.Start, err = w.now(ctx); err != nil {
		return s, err
	}
	if err := w.get(ctx, &s.Sets, "setauthorities"); err != nil {
		return s, err
	}
	s.End, err = w.now(ctx)
	s.End.Boottime += uptimeTick
	return s, err
}

func (w watcher) get(ctx context.Context, v any, args ...string) error {
	argv := slices.Concat([]string{"kubectl", "--kubeconfig", w.kubeconfig, "--request-timeout=10s", "get", "-o", "json"}, args)
	out, _, err := w.exec(ctx, argv, nil)
	if err != nil {
		return fmt.Errorf("get %s: %w", args[0], err)
	}
	return json.Unmarshal(out, v)
}

// uptimeTick is the resolution of /proc/uptime, which rounds down.
const uptimeTick = int64(10 * time.Millisecond)

// now reads the node's clock: /proc/uptime is its CLOCK_BOOTTIME.
func (w watcher) now(ctx context.Context) (stamp, error) {
	out, _, err := w.exec(ctx, w.clock, nil)
	if err != nil {
		return stamp{}, fmt.Errorf("the node's clock: %w", err)
	}
	f := strings.Fields(string(out))
	if len(f) != 3 {
		return stamp{}, fmt.Errorf("the node's clock is %q", out)
	}
	up, err := strconv.ParseInt(strings.Replace(f[1], ".", "", 1), 10, 64)
	return stamp{f[0], up * uptimeTick}, err
}
