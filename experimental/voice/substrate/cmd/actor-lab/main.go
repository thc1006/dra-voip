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

// Command actor-lab takes two Agent Substrate Actors through one lifecycle
// and prints the time of each step.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/experimental/voice/substrate"
)

func run() error {
	var c substrate.Client
	var l lab
	flag.StringVar(&c.Binary, "binary", "", "kubectl-ate to run (default: the one on the PATH)")
	flag.StringVar(&c.Atespace, "atespace", "", "atespace that only this run uses")
	flag.StringVar(&c.Namespace, "namespace", "", "namespace of the WorkerPool")
	flag.StringVar(&c.Pool, "pool", "", "WorkerPool the Actors must run on")
	flag.StringVar(&c.Runtime, "runtime", "", "runtime the Actors must run under: gvisor or microvm")
	flag.StringVar(&l.prefix, "prefix", "", "new name; the Actors are NAME-a and NAME-b")
	flag.StringVar(&l.template, "template", "", "ActorTemplate of voice-worker")
	flag.StringVar(&l.mode, "mode", "normal", "what ends the first Actor: normal, eviction or crash")
	fidelity := flag.String("fidelity", "memory", "what a snapshot must hold: memory, rootfs or volumes")
	timeout := flag.Duration("timeout", 5*time.Minute, "limit of the whole run")
	execute := flag.Bool("execute", false, "create the two Actors, which stay afterwards")
	flag.Parse()
	l.fidelity = map[string]string{"memory": substrate.Memory, "rootfs": substrate.RootFS, "volumes": substrate.Volumes}[*fidelity]
	if flag.NArg() != 0 || l.prefix == "" || l.template == "" || l.fidelity == "" || *timeout <= 0 {
		return errors.New("needs -prefix, -template, a known -fidelity, a positive -timeout and no arguments")
	}
	if l.mode != "normal" && l.mode != "eviction" && l.mode != "crash" {
		return fmt.Errorf("unknown -mode %q", l.mode)
	}
	if !*execute {
		return errors.New("nothing was sent: -execute creates two Actors in the current context")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	l.actors, l.runtime, l.every, l.out = c, c.Runtime, time.Second, json.NewEncoder(os.Stdout)
	return l.run(ctx)
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
