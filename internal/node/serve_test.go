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
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
)

// The socket goes to the relay UID only on a real node.
func init() { chownSocket = func(string, int, int) error { return nil } }

// ask sends AuthorizeStart on uid's socket and returns the reply.
func (tn *testNode) ask(uid string) (authority.Reply, error) {
	return tn.send(uid, authority.Request{V: 1, Op: authority.OpAuthorizeStart})
}

// send sends r on uid's socket and returns the reply.
func (tn *testNode) send(uid string, r authority.Request) (authority.Reply, error) {
	// Through the directory's fd, so that a long temp directory does not
	// push the address past 108 bytes.
	d, err := os.Open(filepath.Join(tn.Claims, uid))
	if err != nil {
		return authority.Reply{}, err
	}
	defer func() { _ = d.Close() }()
	c, err := net.Dial("unix", fmt.Sprintf("/proc/self/fd/%d/%s", d.Fd(), files.SocketName))
	if err != nil {
		return authority.Reply{}, err
	}
	defer func() { _ = c.Close() }()
	if _, err := c.Write(authority.EncodeRequest(r)); err != nil {
		return authority.Reply{}, err
	}
	line, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil {
		return authority.Reply{}, err
	}
	return authority.DecodeReply(line[:len(line)-1])
}

// A prepared claim's socket answers once Prepare returns, a replay keeps
// it, and Unprepare closes it with the config directory.
func TestPrepareServesSocket(t *testing.T) {
	tn := newTestNode(t)
	for range 2 {
		tn.mustPrepare(t)
		// No gateIngress socket: the reply comes from the claim's handler.
		if r, err := tn.ask(testUID); err != nil || r.Op != authority.OpAuthorizeStart || r.Result != authority.Unavailable {
			t.Fatalf("reply %+v, %v; want Unavailable for AuthorizeStart", r, err)
		}
	}
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	if r, err := tn.ask(testUID); err == nil {
		t.Errorf("reply %+v after Unprepare", r)
	}
	if len(tn.servers) != 0 {
		t.Errorf("servers %v after Unprepare", tn.servers)
	}
}

// returnWait bounds what must not wait for a request in flight, slow fsyncs included.
const returnWait = 10 * time.Second

// Unprepare closes the socket of a request in flight and returns without
// waiting for it: the request may wait on the API, and the helper runs
// Prepare and Unprepare one at a time.
func TestUnprepareDuringAuthorize(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
	unprepared := make(chan error, 1)
	// Unprepare closes the connection, so ask may return before the CAS
	// has seen Unprepare return: it waits for the CAS's answer first.
	returned := make(chan bool, 1)
	tn.api.onCAS = func() {
		tn.api.onCAS = nil
		go func() { unprepared <- tn.unprepare(t, testUID) }()
		select {
		case err := <-unprepared:
			unprepared <- err
			returned <- true
		case <-time.After(returnWait):
			returned <- false
		}
	}
	if r, err := tn.ask(testUID); err == nil {
		t.Errorf("reply %+v, want the connection closed", r)
	}
	during := <-returned
	if err := <-unprepared; err != nil || !during {
		t.Errorf("Unprepare: %v, returned during the CAS %v; want it back within %v", err, during, returnWait)
	}
	if err := tn.configDir(); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("config directory: %v, want it gone", err)
	}
	if b := tn.block(t); b.State == "Starting" {
		t.Errorf("block %s held by %q", b.State, b.ClaimUID)
	}
}

// stopServingAll, as Run ends, still waits for the request in flight on
// a socket that Unprepare closed.
func TestStopServingAllAfterUnprepare(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
	stopped := make(chan struct{})
	tn.api.onCAS = func() {
		tn.api.onCAS = nil
		if err := tn.unprepare(t, testUID); err != nil {
			t.Errorf("Unprepare: %v", err)
		}
		go func() {
			tn.stopServingAll()
			close(stopped)
		}()
		select {
		case <-stopped:
			t.Error("stopServingAll returned with a request in its CAS")
		case <-time.After(100 * time.Millisecond):
		}
	}
	_, _ = tn.ask(testUID)
	<-stopped
}

// txid returns bbolt's transaction ID, which every write commit moves.
func (tn *testNode) txid(t *testing.T) int {
	t.Helper()
	var id int
	if err := tn.Ledger.DB.View(func(tx *bolt.Tx) error { id = tx.ID(); return nil }); err != nil {
		t.Fatal(err)
	}
	return id
}

// A caller the claim socket refuses is refused before AuthorizeStart runs,
// and writes nothing to state.db: neither the record's generations nor
// bbolt's transaction ID move.
func TestRefusedCallerWritesNothing(t *testing.T) {
	tn := newTestNode(t)
	tn.mustPrepare(t)
	tn.Caller = func(int, int, string) (proc.Identity, error) { return proc.Identity{}, errors.New("not the relay") }
	gen := func() state.Gen {
		var g state.Gen
		if err := state.View(tn.Ledger.DB, func(tx *state.LocalTx) (err error) { g, err = tx.Gen(testRecord); return err }); err != nil {
			t.Fatal(err)
		}
		return g
	}
	g0, txid0 := gen(), tn.txid(t)
	if r, err := tn.ask(testUID); err != nil || r.Result != authority.CallerRejected {
		t.Fatalf("reply %+v, %v; want CallerRejected", r, err)
	}
	if g, txid := gen(), tn.txid(t); g != g0 || txid != txid0 {
		t.Errorf("after a refused caller: gen %+v, txid %d; want %+v, %d", g, txid, g0, txid0)
	}
	if strings.Contains(tn.log.String(), `"kind":"authorize-result"`) {
		t.Error("an authorize-result event: AuthorizeStart ran for a refused caller")
	}
}

// blockedWriter holds the write of the first event of kind until release
// closes.
type blockedWriter struct {
	kind             string
	entered, release chan struct{}
}

func (w blockedWriter) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(`"kind":"`+w.kind+`"`)) {
		close(w.entered)
		<-w.release
	}
	return len(p), nil
}

// The end of a relay closes its claim's socket and does not wait for a
// request in flight.
func TestRelayEndedDuringRequest(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	tn.started(t, &alive)
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	log := tn.Events
	w := blockedWriter{"authorize-result", make(chan struct{}), make(chan struct{})}
	tn.Events = events.New(w, testUID, 0, func() (int64, int64) { return 0, 0 })
	tn.block(t) // the socket's goroutine views state.db first, so it reads Events after this
	asked := make(chan struct{})
	go func() {
		_, _ = tn.ask(testUID)
		close(asked)
	}()
	<-w.entered
	tn.Events, alive = log, false
	ended := make(chan error, 1)
	go func() { ended <- tn.WatchEpochs(context.Background()) }()
	select {
	case err := <-ended:
		ended <- err
	case <-time.After(returnWait):
		t.Errorf("the relay's end still waits for the request after %v", returnWait)
	}
	close(w.release)
	if err := <-ended; err != nil {
		t.Error(err)
	}
	if err := tn.configDir(); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("config directory: %v, want it gone", err)
	}
	<-asked
}
