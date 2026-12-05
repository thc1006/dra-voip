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
	"fmt"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
)

const pollEvery = 200 * time.Millisecond

// quitWait bounds how long a UA may take to exit after q; a variable for tests.
var quitWait = 60 * time.Second

// poll calls try until it returns true or an error, or timeout passes.
func poll(ctx context.Context, timeout time.Duration, try func() (bool, error)) error {
	deadline := time.Now().Add(timeout)
	for {
		if ok, err := try(); ok || err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("not within %v", timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

// waitLog waits for want in a container's log.
func waitLog(ctx context.Context, rt *containers.Runtime, name, want string, timeout time.Duration) error {
	var log []byte
	err := poll(ctx, timeout, func() (bool, error) {
		var err error
		log, err = rt.Logs(ctx, name)
		return strings.Contains(string(log), want), err
	})
	if err != nil {
		return fmt.Errorf("%s did not log %q: %w; its last lines:\n%s", name, want, err, lastLines(string(log), 20))
	}
	return nil
}

func lastLines(s string, n int) string {
	l := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return strings.Join(l[max(0, len(l)-n):], "\n")
}

// waitUA waits for pjsua's menu prompt, then checks that pjsua is alive:
// pjsua exits 0 even when it fails to initialize.
func waitUA(ctx context.Context, rt *containers.Runtime, name string, timeout time.Duration) error {
	var last error
	err := poll(ctx, timeout, func() (bool, error) {
		last = rt.Exec(ctx, name, "grep", "-qF", ">>> ", "/run/pjsua/stdout.log")
		return last == nil, nil
	})
	if err != nil {
		return fmt.Errorf("%s: no pjsua menu prompt: %w; last check: %v", name, err, last)
	}
	if err := rt.Exec(ctx, name, "sh", "-c", `kill -0 "$(cat /run/pjsua/pjsua.pid)"`); err != nil {
		return fmt.Errorf("%s: pjsua is not running: %w", name, err)
	}
	return nil
}

// quitUA sends q to pjsua, so it writes the WAV lengths, and returns the
// container's exit code.
func quitUA(ctx context.Context, rt *containers.Runtime, name string) (int, error) {
	if err := rt.Exec(ctx, name, "sh", "-c", `printf "q\n" > /run/pjsua/stdin`); err != nil {
		return 0, fmt.Errorf("%s: cannot send q: %w", name, err)
	}
	ctx, cancel := context.WithTimeoutCause(ctx, quitWait, fmt.Errorf("%s did not exit within %v of q", name, quitWait))
	defer cancel()
	code, err := rt.Wait(ctx, name)
	if err != nil && ctx.Err() != nil {
		err = fmt.Errorf("%w: %w", context.Cause(ctx), err)
	}
	return code, err
}
