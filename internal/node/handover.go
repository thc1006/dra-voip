//go:build linux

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

package node

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/internal/state"
)

// Handover lets the dra-voip-node of a new Pod ask the one that holds the
// lock to stop. Only the lock says which of them serves the node.
type Handover struct {
	PodUID string
	Dir    string // the Pod's own directory, which outlives its container
	Socket string // where the holder takes requests; only root may connect

	ready time.Duration // handoverTimes.ready, or less in a test
}

// HandoverSocket is Handover's Socket outside tests.
const HandoverSocket = "/run/dra-voip/handover"

// handoverTimes are the waits of a handover, shorter in tests. After a
// yield the new Pod tries the lock first; after a new Pod that failed, the
// one that yielded to it does.
var handoverTimes = struct {
	ask     time.Duration // between two tries of a Pod that never held the lock
	poll    time.Duration // of any other
	yielded time.Duration // before the first try, after a yield
	failed  time.Duration // the same, if the last holding was never ready
	ready   time.Duration // from a lock that was yielded to ready
	answer  time.Duration // for one request
}{200 * time.Millisecond, time.Second, 5 * time.Second, 15 * time.Second, 5 * time.Minute, 2 * time.Second}

// The phases of a Pod's handover record. "" is a Pod that never held the lock.
const (
	phaseHolding = "holding" // it got the lock and was not ready yet
	phaseReady   = "ready"
	phaseYielded = "yielded"
)

// handoverRecord is what a Pod keeps in its Dir.
type handoverRecord struct {
	Phase     string   `json:"phase"`
	YieldedTo []string `json:"yieldedTo,omitempty"` // Pod UIDs, each only once
	Asked     bool     `json:"asked,omitempty"`     // it asked for the lock, and was never ready
	Standby   bool     `json:"standby,omitempty"`   // ready before it yielded, and not again since
}

// handover is a Pod's side of handovers.
type handover struct {
	Handover
	mu    sync.Mutex // guards rec once the lock is held
	rec   handoverRecord
	asked bool      // the lock may come from a yield: rec.Asked when it was taken
	since time.Time // when it was taken
}

// openHandover reads the record of c's Pod. One that a crash cut counts as
// that of a node that failed: it asks nobody and lets others go first.
func openHandover(c Handover) (*handover, error) {
	c.ready = cmp.Or(c.ready, handoverTimes.ready)
	h := &handover{Handover: c}
	b, err := os.ReadFile(h.path())
	if errors.Is(err, fs.ErrNotExist) {
		return h, nil
	}
	if err != nil {
		return nil, fmt.Errorf("handover record: %w", err)
	}
	if err := json.Unmarshal(b, &h.rec); err != nil {
		slog.Warn("handover record", "err", err)
		h.rec = handoverRecord{Phase: phaseHolding}
	}
	return h, nil
}

func (h *handover) path() string { return filepath.Join(h.Dir, "handover.json") }

// StandsBy reports whether the Pod whose own directory is dir yielded after
// it had become ready, and waits for the lock or got it back at most
// handoverTimes.ready ago. Such a Pod must count as ready: with maxSurge, a
// DaemonSet deletes an old Pod that is not ready once there is a new one.
func StandsBy(dir string) bool {
	h, err := openHandover(Handover{Dir: dir})
	if err != nil || !h.rec.Standby {
		return false
	}
	fi, err := os.Stat(h.path())
	return err == nil && (h.rec.Phase == phaseYielded || time.Since(fi.ModTime()) < handoverTimes.ready)
}

// set writes the record with phase and one more yieldedTo, if any, and
// then takes it over.
func (h *handover) set(phase string, yieldedTo ...string) error {
	rec := handoverRecord{phase, slices.Concat(h.rec.YieldedTo, yieldedTo), phase != phaseReady && h.rec.Asked,
		phase != phaseReady && (h.rec.Standby || h.rec.Phase == phaseReady)}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	tmp := h.path() + ".tmp"
	if err = os.WriteFile(tmp, b, 0o600); err == nil {
		err = os.Rename(tmp, h.path())
	}
	if err != nil {
		return fmt.Errorf("handover record: %w", err)
	}
	h.rec = rec
	return nil
}

// lock takes the lock with take. While another process holds it, lock tries
// again until ctx ends, and a Pod that never held it asks the holder to yield.
func (h *handover) lock(ctx context.Context, take func() (*state.Lock, error)) (*state.Lock, error) {
	first, every := time.Duration(0), handoverTimes.poll
	switch h.rec.Phase {
	case "":
		every = handoverTimes.ask
	case phaseYielded:
		first = handoverTimes.yielded
	case phaseHolding:
		first = handoverTimes.failed
	}
	t := time.NewTimer(first)
	defer t.Stop()
	answer := ""
	for said := false; ; {
		select {
		case <-ctx.Done():
			return nil, errStoppedWaiting
		case <-t.C:
		}
		l, err := take()
		if err == nil {
			h.asked = h.rec.Asked
			// A second start with the lock does not begin StandsBy's time again.
			if h.rec.Phase != phaseReady && h.rec.Phase != phaseHolding {
				err = h.set(phaseHolding)
			}
			if err != nil {
				return nil, errors.Join(err, l.Close())
			}
			return l, nil
		}
		if !errors.Is(err, syscall.EADDRINUSE) && !errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, err
		}
		if !said {
			slog.Info("waiting for the lock", "phase", h.rec.Phase, "standby", h.rec.Standby, "err", err)
			said = true
		}
		if h.rec.Phase == "" && answer == "" {
			// Written first: the answer may be lost, or this container end.
			if !h.rec.Asked {
				h.rec.Asked = true
				if err := h.set(""); err != nil {
					return nil, err
				}
			}
			if answer = h.ask(); answer != "" {
				slog.Info("asked the holder to yield", "answer", answer)
			}
		}
		t.Reset(every)
	}
}

// ask returns the holder's answer, or "" if none came, as while it starts
// or if its release takes no requests.
func (h *handover) ask() string {
	c, err := net.DialTimeout("unix", h.Socket, handoverTimes.answer)
	if err != nil {
		return ""
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(handoverTimes.answer))
	if _, err := fmt.Fprintln(c, h.PodUID); err != nil {
		return ""
	}
	s, err := bufio.NewReader(io.LimitReader(c, 64)).ReadString('\n')
	if err != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

// serve takes requests on the socket until ctx ends or one is granted,
// which calls yield with the Pod's UID. The caller holds the lock, so a
// socket file there is of a holder that is gone.
func (h *handover) serve(ctx context.Context, yield func(pod string)) error {
	if err := os.Remove(h.Socket); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	l, err := net.Listen("unix", h.Socket)
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	if err := os.Chmod(h.Socket, 0o600); err != nil {
		return err
	}
	h.accept(ctx, l, yield)
	return nil
}

// accept is serve on the listener l. A failed Accept, as when the process
// has no file descriptor left, is tried again after handoverTimes.poll.
func (h *handover) accept(ctx context.Context, l net.Listener, yield func(pod string)) {
	defer context.AfterFunc(ctx, func() { _ = l.Close() })()
	for {
		c, err := l.Accept()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.Warn("handover request not accepted, retrying", "err", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(handoverTimes.poll):
			}
			continue
		}
		pod, ok := h.answer(c)
		_ = c.Close()
		if ok {
			yield(pod)
			return
		}
	}
}

// answer reads the request on c and answers it. ok reports that h yields to pod.
func (h *handover) answer(c net.Conn) (pod string, ok bool) {
	_ = c.SetDeadline(time.Now().Add(handoverTimes.answer))
	s, err := bufio.NewReader(io.LimitReader(c, 64)).ReadString('\n')
	pod = strings.TrimSpace(s)
	if err != nil || pod == "" {
		return "", false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if pod == h.PodUID || slices.Contains(h.rec.YieldedTo, pod) {
		_, _ = fmt.Fprintln(c, "refused")
		return pod, false
	}
	if h.rec.Phase == phaseHolding {
		h.rec.Standby = StandsBy(h.Dir) // its time may be over
	}
	if err := h.set(phaseYielded, pod); err != nil {
		slog.Warn("handover refused", "pod", pod, "err", err)
		_, _ = fmt.Fprintln(c, "refused")
		return pod, false
	}
	_, _ = fmt.Fprintln(c, "yield")
	return pod, true
}

// ErrYielded is Run's error once it yielded the node to another Pod. The
// caller runs it again in the same container, to wait for the lock.
var ErrYielded = errors.New("yielded the node to another Pod")

// endedBy returns the error of a Run that ends with err after the handover
// ended it with handed, if not nil. What only the end cut off does not count.
func endedBy(handed *error, err error) error {
	if handed != nil && (err == nil || errors.Is(err, context.Canceled)) {
		return *handed
	}
	return err
}

// errStoppedWaiting is lock's error once its ctx ends.
var errStoppedWaiting = errors.New("stopped while waiting for the lock")

// errNotReady ends a node that was not ready in time after another yielded
// to it, so that the other one takes the lock back.
var errNotReady = errors.New("not ready in time after a handover")

// watch waits until unready returns "", and records that. If h asked for the
// lock, it calls giveUp when that comes later than h.ready after h.since.
func (h *handover) watch(ctx context.Context, unready func() string, giveUp func(error)) {
	t := time.NewTicker(handoverTimes.ask)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		why := unready()
		switch {
		case why == "":
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.rec.Phase == phaseHolding {
				slog.Info("serving the node", "standby", h.rec.Standby)
				if err := h.set(phaseReady); err != nil {
					slog.Warn("handover", "err", err)
				}
			}
			return
		case h.asked && time.Since(h.since) > h.ready:
			giveUp(fmt.Errorf("%w: %s", errNotReady, why))
			return
		}
	}
}
