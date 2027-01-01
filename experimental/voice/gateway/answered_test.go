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

package gateway

import (
	"bytes"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/experimental/voice"
	"github.com/thc1006/dra-voip/test/media/inject"
)

func TestReserve(t *testing.T) {
	dir := t.TempDir()
	call := func(id, tag string) request { return request{callID: id, fromTag: tag} }
	results := make(chan error)
	for range 64 {
		go func() { results <- reserve(dir, "lab", call("ab", "c")) }()
	}
	won := 0
	for range 64 {
		if err := <-results; err == nil {
			won++
		} else if !errors.Is(err, fs.ErrExist) {
			t.Error(err)
		}
	}
	if won != 1 {
		t.Errorf("%d of 64 reserved the call, want 1", won)
	}
	for _, tc := range []struct {
		tenant string
		r      request
	}{{"lab", call("a", "bc")}, {"lab", call("ab", "d")}, {"lab2", call("ab", "c")}} {
		if err := reserve(dir, tc.tenant, tc.r); err != nil {
			t.Errorf("another call %+v: %v", tc, err)
		}
	}
	if err := reserve(filepath.Join(dir, "none"), "lab", call("ab", "c")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("reserve without the directory = %v", err)
	}
}

// TestAnsweredBefore has a second Endpoint get the INVITE of a call that the
// first one left without a BYE.
func TestAnsweredBefore(t *testing.T) {
	dir := t.TempDir()
	e := func() *Endpoint {
		return &Endpoint{Worker: voice.Trusted{}, Budget: limit, Audio: inject.PCMU(660, 8000, 5), Answered: dir, Session: voice.Config{Live: true}}
	}
	l := start(t, e())
	l.ack(l.answer())
	l.reply(l.e.Audio)
	r, err := parseRequest(l.invite())
	if err != nil {
		t.Fatal(err)
	}
	if err := reserve(dir, l.e.Session.Tenant, r); !errors.Is(err, fs.ErrExist) {
		t.Errorf("the call of %s is not there: %v", l.e.Session.Tenant, err)
	}

	l = start(t, e())
	l.send(l.proxy, l.e.SIP, l.invite())
	refusal := l.receive(l.proxy)
	if !bytes.HasPrefix(refusal, []byte("SIP/2.0 486 ")) || bytes.Contains(refusal, []byte("m=audio")) {
		t.Fatalf("answer %q, want a 486 without SDP", refusal)
	}
	if again := l.receive(l.proxy); !bytes.Equal(again, refusal) {
		t.Errorf("without an ACK the endpoint sent %q, want the 486 again", again)
	}
	_, to, _ := strings.Cut(string(refusal), "To: ")
	to, _, _ = strings.Cut(to, "\r\n")
	l.ack(to)
	l.served()
	l.silent()
	if len(l.events) != 0 {
		t.Errorf("a refused call opened a session: %+v", <-l.events)
	}
}

func TestNoAnsweredDirectory(t *testing.T) {
	l := start(t, &Endpoint{Worker: voice.Trusted{}, Budget: limit, Answered: filepath.Join(t.TempDir(), "none")})
	l.send(l.proxy, l.e.SIP, l.invite())
	if err := <-l.done; !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Serve() = %v, want an error before any answer", err)
	}
}
