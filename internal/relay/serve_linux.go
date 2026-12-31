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
	"encoding/hex"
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
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/sockdiag"
)

// confirmBudget bounds ConfirmStart's retries, a guess until the lab measures one.
const confirmBudget = 25 * time.Second

// barrierPoll is how often a draining relay checks the gate's barrier.
const barrierPoll = time.Second

// drainLogEvery is how often a draining relay logs its open calls.
var drainLogEvery = time.Minute

// rStop of the grace period is kept for the termination record and
// RTPengine's stop, a guess until the lab measures it.
const rStop = 30 * time.Second

// registerWait is how long a relay waits for Registered before it is ready
// without it, a guess. The executor registers no epoch while Kamailio is
// down, and none whose set was last applied by an executor with another
// record.
var registerWait = 30 * time.Second

// errSIGTERM ends a relay whose grace period leaves no time to drain;
// errDrainIncomplete one whose drain the reserve point cut short.
var (
	errSIGTERM         = errors.New("SIGTERM")
	errDrainIncomplete = errors.New("drain incomplete")
)

// Serve runs the relay of epoch under protocol 2, through c, until ctx
// ends, RTPengine exits, the gate on gate ends or the drain ends; it
// closes gate. RTPengine starts only after ConfirmStart's OK, and the
// gate, with journal j, and ReadyToRegister only after RTPengine passed
// its checks. A drain that comes before ConfirmStart is sent ends Serve
// at once: the node then cleans the unconfirmed block. A drain pushed
// later, one the gate starts when its journal is full, or SIGTERM, closes
// the gate's admission and is reported with ReportDraining; once the
// gate's barrier holds and its journal is sealed, ReportDrainComplete's
// OK ends Serve with nil. After SIGTERM the drain has until grace less
// rStop, and ends with errDrainIncomplete there; a grace with no time for
// a drain has SIGTERM end Serve at once with nil. The relay is ready, on
// the socket readyPath, once RTPengine passed its checks and the node says
// that Kamailio has the epoch registered, or registerWait after
// ReadyToRegister's OK. The gate's totals go to the node with ReportStats
// every statsEvery, before each ReportDraining, before ReportDrainComplete
// and when RTPengine or the gate fails.
func Serve(ctx context.Context, e files.Endpoint, gate *net.UDPConn, j *journal.Journal, c *Client, epoch string, grace time.Duration, readyPath string, log *slog.Logger) error {
	defer func() { _ = gate.Close() }()
	id, err := ids.ParseEpochID(epoch)
	if err != nil {
		return err
	}
	if drain, _ := pushed(c, epoch); drain || ctx.Err() != nil {
		log.Info("drained before ConfirmStart", "epoch", epoch)
		return nil
	}
	// From ConfirmStart's OK, SIGTERM is a drain request that has until
	// the reserve point, grace less rStop after SIGTERM, to end in the
	// drain report; with no time for that, it ends the relay at once.
	life, stop := context.WithCancelCause(context.WithoutCancel(ctx))
	defer stop(nil)
	var sigterm <-chan struct{}
	onSIGTERM := func() { stop(errSIGTERM) }
	if grace > rStop {
		sigterm = ctx.Done()
		onSIGTERM = func() { time.AfterFunc(grace-rStop, func() { stop(errDrainIncomplete) }) }
	}
	defer context.AfterFunc(ctx, onSIGTERM)()
	// From here a drain waits for the reply: RTPengine starts on OK, as
	// the drain needs its answer (design L513). Unavailable means the node
	// did not commit, so after SIGTERM only a lost reply is sent again.
	unavailable := false
	_, err = retry(context.WithoutCancel(ctx), confirmBudget, func(rctx context.Context) (authority.Reply, error) {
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
	if err := fault.Point(fault.RelayBeforeChild); err != nil {
		return err
	}
	rtp, err := startRTPengine(e)
	if err != nil {
		return err
	}
	defer rtp.stop(log)
	log.Info("rtpengine started", "pid", rtp.cmd.Process.Pid)
	backend, err := rtp.check(life, e.RelayBackend.Port, log)
	if err != nil {
		if life.Err() != nil {
			err = context.Cause(life)
		}
		if errors.Is(err, errSIGTERM) {
			return nil
		}
		return withRecord(err, func(cause error) error {
			_, err := j.Terminate(epoch, cause.Error())
			return err
		})
	}
	log.Info("rtpengine passed its checks", "epoch", epoch)
	// RTPengine's exit and the end of the gate end the relay, once and
	// for good (design L507): whichever comes first is the cause.
	sctx, fail := context.WithCancelCause(life)
	defer fail(nil)
	// A node restarted in the same boot serves the socket again.
	go c.Reconnect(sctx)
	go func() {
		select {
		case <-rtp.exited:
			fail(fmt.Errorf("rtpengine exited: %v", rtp.err))
		case <-sctx.Done():
		}
	}()
	g := newEpochGate(e.ClaimUID, id, ngBackend{backend, bufio.NewReader(backend), log}, j)
	st := &statsReporter{c: c, g: g, epoch: epoch, log: log}
	// Runs after the gate's end below: a report may wait for the gate.
	defer st.stop()
	gated := make(chan struct{})
	go func() {
		defer close(gated)
		fail(fmt.Errorf("gate: %w", serveNG(gate, log, g.deadline, g.handle)))
	}()
	// The gate ends before RTPengine is stopped.
	defer func() {
		_ = gate.Close()
		_ = backend.Close()
		<-gated
	}()
	// What ended sctx, unless a SIGTERM with no time to drain did, is the
	// journal's termination. No record follows it, so a report then has them
	// all; past the reserve point the time is for the relay's stop.
	end := func() error {
		cause := context.Cause(sctx)
		if errors.Is(cause, errSIGTERM) {
			return nil
		}
		err := withRecord(cause, g.terminate)
		if !errors.Is(cause, errDrainIncomplete) {
			// The gate answers no more offers, however long the report takes.
			_ = gate.Close()
			st.stop()
			st.report(context.WithoutCancel(sctx))
		}
		return err
	}
	// A drain asked for in Starting skips ReadyToRegister (design L1148).
	// Registered can come before its OK, when an earlier OK was lost.
	registered := false
	ready := authority.Request{Op: authority.OpReadyToRegister, Epoch: epoch}
	drain, err := untilOK(sctx, c, ready, func() bool {
		drain, reg := pushed(c, epoch)
		registered = registered || reg
		return drain || sigterm != nil && ctx.Err() != nil
	}, log)
	switch {
	case sctx.Err() != nil:
		return end()
	case err != nil:
		return withRecord(fmt.Errorf("ReadyToRegister: %w", err), g.terminate)
	}
	if !drain {
		st.start(sctx)
	}
	var l net.Listener
	defer func() {
		if l != nil {
			_ = l.Close()
		}
	}()
	unregistered := time.After(registerWait)
	for !drain {
		if registered && l == nil {
			if l, err = ServeReady(readyPath); err != nil {
				return withRecord(fmt.Errorf("ready socket: %w", err), g.terminate)
			}
		}
		select {
		case <-sctx.Done():
			return end()
		case <-g.full:
			log.Info("journal full", "epoch", epoch)
			drain = true
		case <-sigterm:
			log.Info("SIGTERM", "epoch", epoch, "reserve", grace-rStop)
			drain = true
		case p := <-c.Pushes():
			drain = p.Push == authority.PushDrainRequest && p.Epoch == epoch
			registered = registered || p.Push == authority.PushRegistered && p.Epoch == epoch
		case <-unregistered:
			if !registered {
				log.Warn("ready without a registration", "epoch", epoch, "waited", registerWait)
			}
			registered = true
		}
	}
	if err := fault.Point(fault.DrainBeforeClose); err != nil {
		return err
	}
	log.Info("drain requested", "epoch", epoch)
	// The report says that admission is closed (design L514).
	closeLogged(g, epoch, log)
	st.stop()
	// The list asks for more calls than the media range can hold, at two
	// ports a call.
	seal, answer, err := awaitSeal(sctx, st, (e.MediaLast-e.MediaFirst+1)/2+1, fail, log)
	switch {
	case sctx.Err() != nil:
		return end()
	case err != nil:
		return withRecord(err, g.terminate)
	}
	// The last totals, with the deletes answered during the drain.
	st.report(sctx)
	// Every attempt carries the same values (design L545).
	report := authority.Request{Op: authority.OpReportDrainComplete, Epoch: epoch, Seq: seal.Seq,
		Digest: hex.EncodeToString(seal.Digest[:]), Answer: answer}
	_, err = untilOK(sctx, c, report, func() bool { return false }, log)
	switch {
	case sctx.Err() != nil:
		return end()
	case err != nil:
		return fmt.Errorf("ReportDrainComplete: %w", err)
	}
	log.Info("drained", "epoch", epoch, "seq", seal.Seq)
	return nil
}

// withRecord writes cause as the journal's termination record through
// write and returns cause, with the write's failure if it failed.
func withRecord(cause error, write func(error) error) error {
	if err := write(cause); err != nil {
		return errors.Join(cause, fmt.Errorf("termination record: %w", err))
	}
	return cause
}

// closeLogged closes g's admission and logs the close. The log's own time
// has milliseconds; a judge orders the close against captured NG replies
// by at, the close's time with microseconds.
func closeLogged(g *epochGate, epoch string, log *slog.Logger) {
	start := g.now()
	sent, at := g.closeAdmission()
	log.Info("admission closed", "epoch", epoch, "sent", sent, "waited", at.Sub(start), "at", at.UTC().Format("2006-01-02T15:04:05.000000Z07:00"))
}

// awaitSeal sends ReportDraining, after st's report, until its OK and
// checks the barrier of st's gate, every barrierPoll, until it holds and
// the journal is sealed; it returns the seal and RTPengine's answer. It
// also reports every statsEvery and logs the open calls every
// drainLogEvery. Once the barrier holds, ReportDraining is
// not sent again: ReportDrainComplete records Draining too (design L514).
// A barrier that fails ends the gate, through fail.
func awaitSeal(ctx context.Context, st *statsReporter, limit int64, fail context.CancelCauseFunc, log *slog.Logger) (journal.Record, string, error) {
	c, g, epoch := st.c, st.g, st.epoch
	reported, next, logged := false, time.Time{}, time.Now()
	for {
		if now := time.Now(); !reported || !now.Before(next) {
			st.report(ctx)
			next = now.Add(statsEvery)
		}
		if !reported {
			r, err := c.Call(ctx, authority.Request{Op: authority.OpReportDraining, Epoch: epoch})
			switch {
			case err == nil && r.Result == authority.OK:
				reported = true
				log.Info("draining", "epoch", epoch)
			case err == nil && !authority.Retryable(r.Result):
				return journal.Record{}, "", fmt.Errorf("ReportDraining: %s: %s", r.Result, r.Detail)
			}
		}
		// A relay that ends now sends no report, so it must not seal.
		if ctx.Err() != nil {
			return journal.Record{}, "", ctx.Err()
		}
		seal, answer, ok, err := g.drained(limit)
		if err != nil {
			fail(fmt.Errorf("gate: barrier: %w", err))
			return journal.Record{}, "", ctx.Err()
		}
		if ok {
			return seal, answer, nil
		}
		if now := time.Now(); now.Sub(logged) >= drainLogEvery {
			calls, unanswered := g.openCalls()
			log.Info("waiting for calls to end", "epoch", epoch, "calls", calls, "unanswered", unanswered)
			logged = now
		}
		select {
		case <-ctx.Done():
			return journal.Record{}, "", ctx.Err()
		case <-time.After(barrierPoll):
		}
	}
}

// untilOK sends r until it gets OK, or until stop reports true before an
// attempt, and says whether stop ended it. It retries Unavailable and
// failed connections as retry does but without a budget: a relay whose
// ReadyToRegister is not answered only stays unregistered, and a drained
// one waits for its report's OK. It warns once when retryBudget has passed.
func untilOK(ctx context.Context, c *Client, r authority.Request, stop func() bool, log *slog.Logger) (bool, error) {
	start, warned, wait := time.Now(), false, firstRetry
	for {
		if stop() {
			return true, nil
		}
		rep, err := c.Call(ctx, r)
		switch {
		case err == nil && rep.Result == authority.OK:
			return false, nil
		case ctx.Err() != nil:
			return false, ctx.Err()
		case err == nil && !authority.Retryable(rep.Result):
			return false, fmt.Errorf("%s: %s", rep.Result, rep.Detail)
		case err == nil:
			err = fmt.Errorf("%s: %s", rep.Result, rep.Detail)
		}
		if !warned && time.Since(start) >= retryBudget {
			log.Warn(r.Op+" still not answered OK", "epoch", r.Epoch, "after", retryBudget, "err", err)
			warned = true
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(wait):
		}
		wait = min(2*wait, maxRetry)
	}
}

// errUnconfirmed ends ConfirmStart's retries after a SIGTERM that came
// while the node had answered Unavailable.
var errUnconfirmed = errors.New("drained before the node confirmed the epoch")

// pushed reads the pushes that wait and reports whether one asks to
// drain epoch, and whether one says that epoch is registered.
func pushed(c *Client, epoch string) (drain, registered bool) {
	for {
		select {
		case p := <-c.Pushes():
			drain = drain || p.Push == authority.PushDrainRequest && p.Epoch == epoch
			registered = registered || p.Push == authority.PushRegistered && p.Epoch == epoch
		default:
			return drain, registered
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

// sockets reads the sockets of the host; a seam for tests.
var sockets = sockdiag.Reader{All: sockdiag.Read, Ports: sockdiag.ReadPorts}

// holdsBackend checks that process pid holds every live socket on
// relayBackend's port, one of them listening: loopback is shared under
// host networking.
func holdsBackend(ctx context.Context, pid int, port uint16) error {
	s, err := sockets.Occupied(ctx, netip.AddrFrom4([4]byte{127, 0, 0, 1}), sockdiag.TCP, port, port)
	if err != nil {
		return err
	}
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
