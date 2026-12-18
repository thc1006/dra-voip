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
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// epoch is a relay epoch as the gate writes it: 32 lowercase hex digits.
const epoch = "0123456789abcdef0123456789abcdef"

// gate answers each datagram on a loopback port with what answer gives.
func gate(t *testing.T, answer func(cookie string) []string) string {
	t.Helper()
	c, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	go func() {
		buf := make([]byte, 65536)
		for {
			n, from, err := c.ReadFrom(buf)
			if err != nil {
				return
			}
			cookie, _, _ := strings.Cut(string(buf[:n]), " ")
			for _, r := range answer(cookie) {
				_, _ = c.WriteTo([]byte(r), from)
			}
		}
	}()
	return c.LocalAddr().String()
}

func TestReplyByCookie(t *testing.T) {
	// A late reply to another request comes first.
	addr := gate(t, func(cookie string) []string { return []string{"other d6:result2:oke", cookie + " d6:result2:oke"} })
	silent := gate(t, func(string) []string { return nil })
	file := filepath.Join(t.TempDir(), "requests.jsonl")
	reqs := `{"name": "a", "entries": [["dra-request-id", "r1"], ["command", "offer"], ["dra-request-id", "r2"]]}
{"name": "b", "at": "300ms", "entries": [["command", "ping"]]}`
	if err := os.WriteFile(file, []byte(reqs), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		addr, reply string
		sends       int
	}{{addr, " d6:result2:oke", 1}, {silent, "", tries}} {
		var out, errOut strings.Builder
		if code := run(t.Context(), []string{"-ng", tc.addr, "-requests", file, "-claim", "u", "-epoch", epoch, "-timeout", "50ms"}, &out, &errOut); code != 0 {
			t.Fatalf("exit status %d, stderr %q", code, errOut.String())
		}
		var names []string
		var sent []time.Time
		for l := range strings.Lines(out.String()) {
			var r record
			if err := json.Unmarshal([]byte(l), &r); err != nil {
				t.Fatal(err)
			}
			want := ""
			if tc.reply != "" {
				cookie, _, _ := strings.Cut(string(r.Sent), " ")
				want = cookie + tc.reply
			}
			if string(r.Reply) != want || len(r.SentAt) != tc.sends {
				t.Errorf("record %s from %s: reply %q after %d sends, want %q after %d", r.Name, tc.addr, r.Reply, len(r.SentAt), want, tc.sends)
			}
			names = append(names, r.Name)
			sent = append(sent, r.SentAt[0])
			if _, req, _ := strings.Cut(string(r.Sent), " "); r.Name == "a" && req != "d14:dra-request-id2:r17:command5:offer14:dra-request-id2:r2e" {
				t.Errorf("request a sent as %q, want its entries in order with the repeated key", req)
			}
		}
		if strings.Join(names, " ") != "a b" || sent[1].Sub(sent[0]) < 250*time.Millisecond {
			t.Errorf("records %q sent at %v, want a, then b about 300ms after the start", names, sent)
		}
	}
}

func TestEncodeLists(t *testing.T) {
	reqs, err := readRequests(strings.NewReader(`{"entries": [["flags", ["trust-address"]], ["replace", ["origin", "session-connection"]], ["x", [[], ["a"]]]]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := "c d5:flagsl13:trust-addresse7:replacel6:origin18:session-connectione1:xllel1:aeee"
	if got := string(encode("c", reqs[0].entries)); got != want {
		t.Errorf("encode = %q, want %q", got, want)
	}
}

func TestUsage(t *testing.T) {
	for _, in := range []string{`{"entries": [["k"]]}`, `{"entries": [[1, "v"]]}`, `{"entries": [["k", 1]]}`, `{"entries": [["k", ["a", {}]]]}`, `{"other": 1}`, `{"at": "soon"}`} {
		if _, err := readRequests(strings.NewReader(in)); err == nil {
			t.Errorf("readRequests(%s) took it", in)
		}
	}
	// with is a good command line with flag k set to v.
	with := func(k, v string) []string {
		args := []string{"-ng", "127.0.0.1:1", "-requests", os.DevNull, "-claim", "u", "-epoch", epoch, "-timeout", "1s"}
		args[slices.Index(args, k)+1] = v
		return args
	}
	if code := run(t.Context(), with("-claim", "u"), &strings.Builder{}, &strings.Builder{}); code != 0 {
		t.Fatalf("ngsend %q: exit status %d, want 0", with("-claim", "u"), code)
	}
	for _, args := range [][]string{nil, with("-ng", "nohost"), with("-requests", "/nonexistent"), with("-timeout", "0s"),
		with("-claim", ""), with("-epoch", ""), with("-epoch", strings.ToUpper(epoch))} {
		if code := run(t.Context(), args, &strings.Builder{}, &strings.Builder{}); code != 2 {
			t.Errorf("ngsend %q: exit status %d, want 2", args, code)
		}
	}
}
