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
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const pollEvery = 200 * time.Millisecond

// quitWait bounds how long a UA may take to take q and exit; a variable for
// tests.
var quitWait = 60 * time.Second

// poll calls try until it returns true or an error, or timeout passes. try
// gets a context that ends then, so that a stuck call ends too, and a true
// it returns after that does not count. The error is ctx's cause when ctx
// ended the wait; a deadline of ctx that passed before its timer ran
// counts as the timeout.
func poll(ctx context.Context, timeout time.Duration, try func(context.Context) (bool, error)) error {
	late := fmt.Errorf("not within %v", timeout)
	ctx, cancel := context.WithTimeoutCause(ctx, timeout, late)
	defer cancel()
	deadline, _ := ctx.Deadline()
	for {
		ok, err := try(ctx)
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		// On a busy host the timer that ends ctx can run after try returns.
		if !time.Now().Before(deadline) {
			return late
		}
		if ok || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(pollEvery):
		}
	}
}

// cut adds why ctx ended, a step's timeout or the run's cancel, to the
// error of a call it cut short.
func cut(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil {
		return fmt.Errorf("%w: %w", context.Cause(ctx), err)
	}
	return err
}

// WaitLog waits for want in a container's log, read from the container's
// log stream when it has one, and reads podman logs once if the stream
// lacks want at the end.
func WaitLog(ctx context.Context, rt *containers.Runtime, name, want string, timeout time.Duration) error {
	_, err := LogWith(ctx, rt, name, want, timeout)
	return err
}

// LogWith is WaitLog that returns the log it found want in.
func LogWith(ctx context.Context, rt *containers.Runtime, name, want string, timeout time.Duration) ([]byte, error) {
	var log []byte
	err := poll(ctx, timeout, func(ctx context.Context) (bool, error) {
		l, err := rt.ReadLog(ctx, name)
		if err == nil {
			log = l
		}
		return strings.Contains(string(log), want), err
	})
	if err == nil {
		return log, nil
	}
	if _, ok := rt.Followed(name); ok {
		lctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		l, lerr := rt.Logs(lctx, name)
		switch {
		case lerr != nil:
			err = fmt.Errorf("%w; podman logs: %w", err, lerr)
		case strings.Contains(string(l), want):
			return l, nil
		default:
			log = l
		}
	}
	return nil, fmt.Errorf("%s did not log %q: %w; its last lines:\n%s", name, want, err, lastLines(string(log), 20))
}

func lastLines(s string, n int) string {
	l := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return strings.Join(l[max(0, len(l)-n):], "\n")
}

// WaitUA waits for pjsua's menu prompt, then checks that pjsua is alive:
// pjsua exits 0 even when it fails to initialize. Both are within timeout.
func WaitUA(ctx context.Context, rt *containers.Runtime, name string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeoutCause(ctx, timeout, fmt.Errorf("not within %v", timeout))
	defer cancel()
	var last error
	err := poll(ctx, timeout, func(ctx context.Context) (bool, error) {
		last = rt.Exec(ctx, name, "grep", "-qF", ">>> ", "/run/pjsua/stdout.log")
		return last == nil, nil
	})
	if err != nil {
		return fmt.Errorf("%s: no pjsua menu prompt: %w; last check: %v", name, err, last)
	}
	if err := rt.Exec(ctx, name, "sh", "-c", `kill -0 "$(cat /run/pjsua/pjsua.pid)"`); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("%s: kill -0 check: %w", name, cut(ctx, err))
		}
		return fmt.Errorf("%s: pjsua is not running: %w", name, err)
	}
	return nil
}

// QuitUA sends q to pjsua, so it writes the WAV lengths, and returns the
// container's exit code. Both are within quitWait.
func QuitUA(ctx context.Context, rt *containers.Runtime, name string) (int, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, quitWait, fmt.Errorf("%s did not quit within %v", name, quitWait))
	defer cancel()
	if err := rt.Exec(ctx, name, "sh", "-c", `printf "q\n" > /run/pjsua/stdin`); err != nil {
		return 0, fmt.Errorf("%s: cannot send q: %w", name, cut(ctx, err))
	}
	code, err := rt.Wait(ctx, name)
	return code, cut(ctx, err)
}

// AnswerUA has pjsua in container name answer the call that rings with 200.
func AnswerUA(ctx context.Context, rt *containers.Runtime, name string) error {
	if err := rt.Exec(ctx, name, "sh", "-c", `printf 'a\n200\n' > /run/pjsua/stdin`); err != nil {
		return fmt.Errorf("%s: cannot answer: %w", name, err)
	}
	return nil
}

// OfferPCMA has pjsua in container name offer its call's peer PCMA alone in
// a re-INVITE, which a pjsua with only PCMU refuses with 500.
func OfferPCMA(ctx context.Context, rt *containers.Runtime, name string) error {
	if err := rt.Exec(ctx, name, "sh", "-c", `printf 'Cp\nPCMA 255\nCp\nPCMU 0\nv\n' > /run/pjsua/stdin`); err != nil {
		return fmt.Errorf("%s: cannot offer PCMA: %w", name, err)
	}
	return nil
}

// WaitUAExit waits, within quitWait, for UA container name to exit without
// a q and returns its exit code.
func WaitUAExit(ctx context.Context, rt *containers.Runtime, name string) (int, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, quitWait, fmt.Errorf("%s did not exit within %v", name, quitWait))
	defer cancel()
	code, err := rt.Wait(ctx, name)
	return code, cut(ctx, err)
}

// udpExchange sends $3 to $1:$2 and prints one datagram back, within 1 s.
// dd also dies with timeout, so nothing is left waiting for a reply.
const udpExchange = `exec 3<>"/dev/udp/$1/$2" && printf %s "$3" >&3 && ` +
	`timeout 1 setpriv --pdeathsig KILL dd bs=65535 count=1 status=none <&3`

// waitPong waits for an NG ping to relay to come back as a pong, sent from
// where the network's bridge is.
func waitPong(ctx context.Context, rt *containers.Runtime, relay topology.Relay, timeout time.Duration) error {
	const ping, pong = "g0run d7:command4:pinge", "g0run d6:result4:ponge"
	var got []byte
	var last error
	err := poll(ctx, timeout, func(ctx context.Context) (bool, error) {
		got, last = rt.InNetns(ctx, "bash", "-c", udpExchange, "bash", relay.IP.String(), strconv.Itoa(int(relay.NGPort)), ping)
		return last == nil && string(got) == pong, nil
	})
	if err != nil {
		return fmt.Errorf("%s did not answer an NG ping: %w; last answer %q, %v", relay.Name, err, got, last)
	}
	return nil
}
