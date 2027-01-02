//go:build g0a && linux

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

package kamailiocfg_test

import (
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// ctlRelay passes what an executor sends Kamailio on to Kamailio's ctl
// socket, a command at a time.
type ctlRelay struct {
	to string
	// before sees a command before Kamailio does, and after before the
	// executor gets the reply. Each may hold the executor there.
	before func(cmd []string)
	after  func(cmd []string, reply string)
}

// listen serves the executors that dial path until t ends.
func (r *ctlRelay) listen(t *testing.T, path string) {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go r.serve(c)
		}
	}()
}

// serve ends the executor's connection when Kamailio's ends.
func (r *ctlRelay) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	k, err := net.Dial("unix", r.to)
	if err != nil {
		return
	}
	defer func() { _ = k.Close() }()
	for {
		msg, vals, err := binrpc.ReadMessage(c)
		if err != nil {
			return
		}
		cmd := words(vals)
		r.before(cmd)
		if _, err := k.Write(msg); err != nil {
			return
		}
		reply, vals, err := binrpc.ReadMessage(k)
		if err != nil {
			r.after(cmd, err.Error())
			return
		}
		r.after(cmd, strings.Join(words(vals), " "))
		if _, err := c.Write(reply); err != nil {
			return
		}
	}
}

// words are vals as text, a struct as {name=value ...}.
func words(vals []binrpc.Value) []string {
	var all []string
	for _, v := range vals {
		var s string
		switch v.Kind {
		case binrpc.Int:
			s = fmt.Sprint(v.Int)
		case binrpc.Struct:
			s = "{" + strings.Join(words(v.Members), " ") + "}"
		case binrpc.Double:
			s = fmt.Sprint(v.Double)
		default:
			s = v.Str
		}
		if v.Name != "" {
			s = v.Name + "=" + s
		}
		all = append(all, s)
	}
	return all
}

// TestCtlRelay passes a request and its reply on, and shows both to its
// callbacks.
func TestCtlRelay(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sock := filepath.Join(dir, "kamailio")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	// Kamailio's side answers with the request's own bytes, as a reply.
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		msg, _, err := binrpc.ReadMessage(c)
		if err != nil {
			return
		}
		msg[1] |= 1 << 4
		_, _ = c.Write(msg)
	}()
	var mu sync.Mutex
	var seen []string
	see := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, s)
	}
	r := &ctlRelay{to: sock, before: func(cmd []string) { see(strings.Join(cmd, " ")) }, after: func(_ []string, reply string) { see(reply) }}
	r.listen(t, filepath.Join(dir, "relay"))
	c, err := binrpc.Dial(t.Context(), filepath.Join(dir, "relay"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	got, err := c.Call(t.Context(), "htable.sets", "cand", 9)
	if err != nil || !slices.Equal(words(got), []string{"htable.sets", "cand", "9"}) {
		t.Errorf("reply %+v, %v", got, err)
	}
	if _, err := c.Call(t.Context(), "core.uptime"); err == nil {
		t.Error("the executor's connection outlives Kamailio's")
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"htable.sets cand 9", "htable.sets cand 9"}; len(seen) < 2 || !slices.Equal(seen[:2], want) {
		t.Errorf("seen %q, want %q first", seen, want)
	}
}

// seqWrites judges the values that an executor writes to a set's key in
// cand.
type seqWrites struct {
	specs  map[int64]v1alpha1.SetAuthoritySpec // what the leaders wrote, by revision
	newest int64                               // the newest revision written
}

// check returns an error for a value that is not of what a leader wrote, is
// older than one before, or makes the set a candidate for a term before
// ack, which the executor had acknowledged by then.
func (w *seqWrites) check(value string, ack int64) error {
	var rev int64
	if _, err := fmt.Sscanf(value, "%d:", &rev); err != nil {
		return fmt.Errorf("%q has no revision: %w", value, err)
	}
	spec, ok := w.specs[rev]
	withdrawn := spec
	withdrawn.Candidate = false
	switch {
	case !ok:
		return fmt.Errorf("%q: no leader wrote revision %d", value, rev)
	case rev < w.newest:
		return fmt.Errorf("%q comes after revision %d", value, w.newest)
	case value != candKey(spec) && value != candKey(withdrawn):
		return fmt.Errorf("%q is not the leader's %q", value, candKey(spec))
	case value != candKey(withdrawn) && spec.Term < ack:
		return fmt.Errorf("%q is of term %d, after the fenceAck of term %d", value, spec.Term, ack)
	}
	w.newest = rev
	return nil
}

func TestSeqWrites(t *testing.T) {
	spec := func(term, rev int64, cand bool) v1alpha1.SetAuthoritySpec {
		return v1alpha1.SetAuthoritySpec{Term: term, Revision: rev, Candidate: cand, ClaimUID: "c", Epoch: "e"}
	}
	for _, c := range []struct {
		name, value string
		ack         int64
		want        string
	}{
		{"applied", "5:1:c:e", 2, ""},
		{"withdrawn", "5:0:c:e", 2, ""},
		{"before the fence", "5:1:c:e", 1, ""},
		{"old term, no candidate", "5:0:c:e", 3, ""},
		{"old term", "5:1:c:e", 3, "of term 2, after the fenceAck of term 3"},
		{"old revision", "3:1:c:e", 2, "comes after revision 4"},
		{"other claim", "5:1:d:e", 2, "is not the leader's"},
		{"made a candidate", "6:1:c:e", 2, "is not the leader's"},
		{"unknown", "9:1:c:e", 2, "no leader wrote"},
		{"no revision", "x", 2, "has no revision"},
	} {
		w := seqWrites{newest: 4, specs: map[int64]v1alpha1.SetAuthoritySpec{3: spec(2, 3, true), 5: spec(2, 5, true), 6: spec(2, 6, false)}}
		err := w.check(c.value, c.ack)
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
		if err == nil && w.newest != 5 {
			t.Errorf("%s: newest %d, want 5", c.name, w.newest)
		}
		if err == nil && w.check(c.value, c.ack) != nil {
			t.Errorf("%s: refused when written again", c.name)
		}
	}
}
