//go:build linux && rtpengine263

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

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/thc1006/dra-voip/internal/relay"
)

// realGate serves the gate of claim-r and epoch on a loopback port, against
// a backend that sends each message it reads to got and answers it as
// RTPengine answers an offer.
func realGate(t *testing.T) (addr string, got <-chan string) {
	t.Helper()
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(t.TempDir(), "journal")
	gateEnd, backend := net.Pipe()
	var wg sync.WaitGroup
	t.Cleanup(func() {
		_ = udp.Close()
		_ = backend.Close()
		wg.Wait()
	})
	msgs := make(chan string, 16)
	wg.Go(func() {
		buf := make([]byte, 65536)
		for {
			n, err := backend.Read(buf)
			if err != nil {
				return
			}
			msgs <- string(buf[:n])
			cookie, _, _ := strings.Cut(string(buf[:n]), " ")
			_, _ = backend.Write([]byte(cookie + " d6:result2:ok3:sdp10:v=0\r\ne=1\r\ne"))
		}
	})
	wg.Go(func() {
		_ = relay.ServeEpochGate(udp, gateEnd, "claim-r", epoch, journal, 1<<20, slog.New(slog.DiscardHandler))
	})
	return udp.LocalAddr().String(), msgs
}

// sendTo runs ngsend with the requests file b to the gate at addr, and
// returns the reply to each request by name.
func sendTo(t *testing.T, addr string, b []byte) map[string]string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "requests.jsonl")
	if err := os.WriteFile(file, b, 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	args := []string{"-ng", addr, "-requests", file, "-claim", "claim-r", "-epoch", epoch}
	if code := run(t.Context(), args, &out, io.Discard); code != 0 {
		t.Fatalf("ngsend %q = %d", args, code)
	}
	replies := map[string]string{}
	for dec := json.NewDecoder(&out); dec.More(); {
		var r record
		if err := dec.Decode(&r); err != nil {
			t.Fatal(err)
		}
		replies[r.Name] = string(r.Reply)
	}
	return replies
}

func TestNG02Gate(t *testing.T) {
	addr, backend := realGate(t)
	replies := sendTo(t, addr, template(t))
	for name, want := range map[string]string{
		"1":  "no dra-request-id",
		"2":  "claim <nil>, epoch " + epoch + " not this gate's",
		"3":  "claim claim-r, epoch <nil> not this gate's",
		"4":  "dra-proto <nil> not supported",
		"5":  `key "dra-request-id" repeated`,
		"6":  `key "dra-relay-epoch" repeated`,
		"7":  `key "call-id" repeated`,
		"8":  "dra-proto 3 not supported",
		"9":  "claim claim-r, epoch " + otherEpoch + " not this gate's",
		"11": "claim claim-r2, epoch " + otherEpoch + " not this gate's",
	} {
		if !strings.Contains(replies[name], "error-reason") || !strings.Contains(replies[name], want) {
			t.Errorf("reply to request %s = %q, want the refusal %q", name, replies[name], want)
		}
	}
	select {
	case m := <-backend:
		t.Fatalf("the backend got %q", m)
	default:
	}

	// A well-keyed offer of a new call-id goes through.
	ok := `{"name": "ok", "entries": [["command", "offer"], ["call-id", "c"], ["from-tag", "f"], ["dra-proto", "2"], ["dra-claim-uid", "claim-r"], ["dra-relay-epoch", "` + epoch + `"], ["dra-request-id", "r1"]]}`
	if reply := sendTo(t, addr, []byte(ok))["ok"]; !strings.Contains(reply, "result2:ok") {
		t.Errorf("reply to a right offer = %q, want ok", reply)
	}
	if m := <-backend; !strings.Contains(m, "7:call-id1:c") {
		t.Errorf("the backend got %q, want the offer of call-id c", m)
	}
}
