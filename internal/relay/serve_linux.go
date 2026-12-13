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

package relay

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/sockdiag"
)

// confirmBudget bounds ConfirmStart's retries, a guess until the lab measures one.
const confirmBudget = 25 * time.Second

// Serve runs the relay of epoch under protocol 2, through c, until ctx
// ends or RTPengine exits. RTPengine starts only after ConfirmStart's OK,
// and ReadyToRegister goes only after RTPengine passed its checks.
// A drain that comes before ConfirmStart is sent ends Serve at once: the
// node then cleans the unconfirmed block.
func Serve(ctx context.Context, e files.Endpoint, c *Client, epoch string, log *slog.Logger) error {
	if ctx.Err() != nil || drainPushed(c, epoch) {
		log.Info("drained before ConfirmStart", "epoch", epoch)
		return nil
	}
	// From here a drain waits for the reply: RTPengine starts on OK, as
	// the drain needs its answer (design L513). Unavailable means the node
	// did not commit, so after SIGTERM only a lost reply is sent again.
	unavailable := false
	_, err := retry(context.WithoutCancel(ctx), confirmBudget, func(rctx context.Context) (authority.Reply, error) {
		if unavailable && ctx.Err() != nil {
			return authority.Reply{}, errUnconfirmed
		}
		r, err := c.Call(rctx, authority.Request{Op: authority.OpConfirmStart, Epoch: epoch})
		unavailable = err == nil && r.Result == authority.Unavailable
		if unavailable && ctx.Err() != nil {
			return r, errUnconfirmed
		}
		return r, err
	})
	if errors.Is(err, errUnconfirmed) {
		log.Info("drained before the node confirmed the epoch", "epoch", epoch)
		return nil
	}
	if err != nil {
		return fmt.Errorf("ConfirmStart: %w", err)
	}
	rtp, err := startRTPengine(e)
	if err != nil {
		return err
	}
	defer rtp.stop(log)
	log.Info("rtpengine started", "pid", rtp.cmd.Process.Pid)
	backend, err := rtp.check(ctx, e.RelayBackend.Port, log)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	defer func() { _ = backend.Close() }()
	if err := register(ctx, c, epoch, log); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("ReadyToRegister: %w", err)
	}
	select {
	case <-ctx.Done():
		return nil
	case <-rtp.exited:
		return fmt.Errorf("rtpengine exited: %v", rtp.err)
	}
}

// register sends ReadyToRegister until it gets OK or a drain is asked
// for (design L1148), retrying Unavailable and failed connections as
// retry does but without a budget: a relay that is not registered only
// stays unready. It warns once when retryBudget has passed.
func register(ctx context.Context, c *Client, epoch string, log *slog.Logger) error {
	start, warned, wait := time.Now(), false, firstRetry
	for {
		if drainPushed(c, epoch) {
			log.Info("drain requested before ReadyToRegister", "epoch", epoch)
			return nil
		}
		r, err := c.Call(ctx, authority.Request{Op: authority.OpReadyToRegister, Epoch: epoch})
		switch {
		case err == nil && r.Result == authority.OK:
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		case err == nil && !authority.Retryable(r.Result):
			return fmt.Errorf("%s: %s", r.Result, r.Detail)
		case err == nil:
			err = fmt.Errorf("%s: %s", r.Result, r.Detail)
		}
		if !warned && time.Since(start) >= retryBudget {
			log.Warn("ReadyToRegister still not answered OK", "epoch", epoch, "after", retryBudget, "err", err)
			warned = true
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait = min(2*wait, maxRetry)
	}
}

// errUnconfirmed ends ConfirmStart's retries after a SIGTERM that came
// while the node had answered Unavailable.
var errUnconfirmed = errors.New("drained before the node confirmed the epoch")

// drainPushed reads the pushes that wait and reports whether one asks to
// drain epoch.
func drainPushed(c *Client, epoch string) bool {
	drain := false
	for {
		select {
		case p := <-c.Pushes():
			drain = drain || p.Push == authority.PushDrainRequest && p.Epoch == epoch
		default:
			return drain
		}
	}
}

// check returns a connection to relayBackend, on port, once RTPengine
// answered a ping there, runs its argv and holds the port (design L504).
func (c *child) check(ctx context.Context, port int64, log *slog.Logger) (net.Conn, error) {
	conn, err := dialBackend(ctx, port, c.exited)
	if errors.Is(err, errExited) {
		return nil, fmt.Errorf("%w: %v", err, c.err)
	}
	if err != nil {
		return nil, err
	}
	// RTPengine has accepted the connection once it answers, so its socket
	// has an inode to look for.
	err = ping(ctx, conn, log)
	if err == nil {
		err = c.runs()
	}
	if err == nil {
		err = holdsBackend(ctx, c.cmd.Process.Pid, uint16(port))
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// ping sends a ping on conn and wants a pong within backendWait.
func ping(ctx context.Context, conn net.Conn, log *slog.Logger) error {
	if err := conn.SetDeadline(time.Now().Add(backendWait)); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()
	r, err := ngBackend{conn, bufio.NewReader(conn), log}.exchange("ping", encodeNG("ping", dict{{"command", "ping"}}))
	if err != nil {
		return fmt.Errorf("ping: %w", err)
	}
	if d, ok := r.(dict); !ok || value(d, "result") != "pong" {
		return fmt.Errorf("ping answered %v", r)
	}
	if !stop() {
		return ctx.Err()
	}
	return conn.SetDeadline(time.Time{})
}

// runs checks that /proc/<pid>/cmdline of RTPengine is its argv.
func (c *child) runs() error {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(c.cmd.Process.Pid) + "/cmdline")
	// An exited child reads as gone, or as empty until it is reaped.
	if errors.Is(err, fs.ErrNotExist) || err == nil && len(b) == 0 {
		<-c.exited
		return fmt.Errorf("%w: %v", errExited, c.err)
	}
	if err != nil {
		return err
	}
	if argv := strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00"); !slices.Equal(argv, c.cmd.Args) {
		return fmt.Errorf("rtpengine runs %q", argv)
	}
	return nil
}

// holdsBackend checks that process pid holds every live socket on
// relayBackend's port, one of them listening: loopback is shared under
// host networking.
func holdsBackend(ctx context.Context, pid int, port uint16) error {
	d, err := sockdiag.Read(ctx, sockdiag.TCP)
	if err != nil {
		return err
	}
	s := sockdiag.Occupied(d, netip.AddrFrom4([4]byte{127, 0, 0, 1}), sockdiag.TCP, port, port)
	if !s.Complete {
		return errors.New("relayBackend: socket scan incomplete")
	}
	listens := false
	for _, k := range s.Live {
		own, err := proc.HoldsSocket(pid, k.Inode)
		if err != nil {
			return err
		}
		if !own {
			return fmt.Errorf("socket %v of relayBackend is not rtpengine's", k.Local)
		}
		listens = listens || k.State == unix.BPF_TCP_LISTEN
	}
	if !listens {
		return errors.New("rtpengine does not listen on relayBackend")
	}
	return nil
}
