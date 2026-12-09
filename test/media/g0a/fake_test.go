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

package g0a

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/thc1006/dra-voip/test/media/containers"
)

// reply answers one podman call.
type reply func(args []string) (stdout, stderr string, err error)

// fixed answers every matching call the same way.
func fixed(stdout string, err error) reply {
	return func([]string) (string, string, error) { return stdout, "", err }
}

// exit is podman exiting with code.
func exit(code int) error {
	return &containers.ExitError{Code: code, Stderr: fmt.Sprintf("exit %d", code)}
}

type rule struct {
	prefix string
	reply  reply
}

// fake is a podman that answers by argv prefix, or hangs, and logs each
// call in order.
// A call no rule matches fails the test, so a missed call cannot pass
// unnoticed; a call with a canceled context is logged as canceled.
type fake struct {
	t     *testing.T
	mu    sync.Mutex
	rules []rule
	log   []string
}

func newFake(t *testing.T) *fake { return &fake{t: t} }

// on answers calls whose space-joined argv starts with prefix. Later rules
// take precedence.
func (f *fake) on(prefix string, r reply) *fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rules = append(f.rules, rule{prefix, r})
	return f
}

// hang makes calls whose argv starts with prefix block until their context
// ends, then fail as exec.CommandContext's kill makes them.
func (f *fake) hang(prefix string) *fake { return f.on(prefix, nil) }

// event adds a non-podman event, such as a capture stop, to the log.
func (f *fake) event(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, s)
}

// calls returns the log so far.
func (f *fake) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.log)
}

// runtime runs podman calls on f; lsmod on the host answers lsmodHost's
// modules, unlogged.
func (f *fake) runtime() *containers.Runtime {
	return &containers.Runtime{Name: "podman", Host: lsmodHost(new([]string)), Cmd: func(ctx context.Context, args ...string) ([]byte, []byte, error) {
		argv := strings.Join(args, " ")
		// Rules match past the flags of a libpod instance; the log keeps them.
		match := argv
		if len(args) >= 4 && args[0] == "--root" {
			match = strings.Join(args[4:], " ")
		}
		if err := ctx.Err(); err != nil {
			// As exec.CommandContext would, run nothing.
			f.event("canceled: " + argv)
			return nil, nil, err
		}
		f.mu.Lock()
		f.log = append(f.log, argv)
		var r reply
		found := false
		for _, ru := range slices.Backward(f.rules) {
			if strings.HasPrefix(match, ru.prefix) {
				r, found = ru.reply, true
				break
			}
		}
		f.mu.Unlock()
		switch {
		case !found:
			f.t.Errorf("unexpected podman call: %s", argv)
			return nil, nil, fmt.Errorf("fake: no rule for %s", argv)
		case r == nil:
			<-ctx.Done()
			f.event("killed: " + argv)
			return nil, nil, errors.New("signal: killed")
		}
		stdout, stderr, err := r(args)
		return []byte(stdout), []byte(stderr), err
	}}
}
