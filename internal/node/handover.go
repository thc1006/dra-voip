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
}

// handoverTimes are the waits of a handover, shorter in tests. After a
// yield the new Pod tries the lock first; after a new Pod that failed, the
// one that yielded to it does.
var handoverTimes = struct {
	ask     time.Duration // between two tries of a Pod that never held the lock
	poll    time.Duration // of any other
	yielded time.Duration // before the first try, after a yield
	failed  time.Duration // the same, if the last holding was never ready
	answer  time.Duration // for one request
}{200 * time.Millisecond, time.Second, 5 * time.Second, 15 * time.Second, 2 * time.Second}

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
}

// handover is a Pod's side of handovers.
type handover struct {
	Handover
	mu    sync.Mutex // guards rec once the lock is held
	rec   handoverRecord
	asked bool // the lock may come from a yield: rec.Asked when it was taken
}

// openHandover reads the record of c's Pod. One that a crash cut counts as
// that of a node that failed: it asks nobody and lets others go first.
func openHandover(c Handover) (*handover, error) {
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

// set writes the record with phase and one more yieldedTo, if any, and
// then takes it over.
func (h *handover) set(phase string, yieldedTo ...string) error {
	rec := handoverRecord{phase, slices.Concat(h.rec.YieldedTo, yieldedTo), phase != phaseReady && h.rec.Asked}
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
			if h.rec.Phase != phaseReady {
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
			slog.Info("waiting for the lock", "phase", h.rec.Phase, "err", err)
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
	defer context.AfterFunc(ctx, func() { _ = l.Close() })()
	for {
		c, err := l.Accept()
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		pod, ok := h.answer(c)
		_ = c.Close()
		if ok {
			yield(pod)
			return nil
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
	if err := h.set(phaseYielded, pod); err != nil {
		slog.Warn("handover refused", "pod", pod, "err", err)
		_, _ = fmt.Fprintln(c, "refused")
		return pod, false
	}
	_, _ = fmt.Fprintln(c, "yield")
	return pod, true
}

// errStoppedWaiting is lock's error once its ctx ends.
var errStoppedWaiting = errors.New("stopped while waiting for the lock")
