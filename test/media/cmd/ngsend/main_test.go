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
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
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
	c, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := c.LocalAddr().String()
	_ = c.Close()
	file := filepath.Join(t.TempDir(), "requests.jsonl")
	reqs := `{"name": "a", "entries": [["dra-request-id", "r1"], ["command", "offer"], ["dra-request-id", "r2"]]}
{"name": "b", "at": "300ms", "entries": [["command", "ping"]]}`
	if err := os.WriteFile(file, []byte(reqs), 0o644); err != nil {
		t.Fatal(err)
	}
	// Only a gate that gives no reply has a short timeout: a stalled host
	// must not make a reply from the other look lost.
	for _, tc := range []struct {
		addr, timeout, reply string
		sends                int
	}{{addr, "30s", " d6:result2:oke", 1}, {silent, "50ms", "", tries}, {refused, "50ms", "", tries},
		// The refusal is read by the next send.
		{refused, "1ns", "", tries}} {
		timeout, err := time.ParseDuration(tc.timeout)
		if err != nil {
			t.Fatal(err)
		}
		var out, errOut strings.Builder
		start := time.Now()
		if code := run(t.Context(), []string{"-ng", tc.addr, "-requests", file, "-claim", "u", "-epoch", epoch, "-timeout", tc.timeout}, &out, &errOut); code != 0 {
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
			for i := 1; i < len(r.SentAt); i++ {
				if d := r.SentAt[i].Sub(r.SentAt[i-1]); d < timeout {
					t.Errorf("record %s from %s: try %d came %v after the one before, want at least %v", r.Name, tc.addr, i+1, d, timeout)
				}
			}
			names = append(names, r.Name)
			sent = append(sent, r.SentAt[0])
			if _, req, _ := strings.Cut(string(r.Sent), " "); r.Name == "a" && req != "d14:dra-request-id2:r17:command5:offer14:dra-request-id2:r2e" {
				t.Errorf("request a sent as %q, want its entries in order with the repeated key", req)
			}
		}
		if strings.Join(names, " ") != "a b" || sent[1].Sub(start) < 300*time.Millisecond {
			t.Errorf("records %q sent at %v, want a, then b no earlier than 300ms after %v", names, sent, start)
		}
	}
}

// A read error other than a timeout or a refusal ends the request.
func TestReadError(t *testing.T) {
	addr := netip.MustParseAddrPort(gate(t, func(string) []string { return nil }))
	c, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(addr))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	time.AfterFunc(50*time.Millisecond, func() { _ = c.Close() })
	if _, err := exchange(ctx, c, request{name: "a"}, 30*time.Second); !errors.Is(err, net.ErrClosed) {
		t.Errorf("exchange on a closed socket = %v, want %v", err, net.ErrClosed)
	}
}

// cancelOnWrite cancels a context at its first write.
type cancelOnWrite struct {
	strings.Builder
	cancel context.CancelFunc
}

func (w *cancelOnWrite) Write(b []byte) (int, error) {
	w.cancel()
	return w.Builder.Write(b)
}

func TestSendTimes(t *testing.T) {
	addr := netip.MustParseAddrPort(gate(t, func(cookie string) []string { return []string{cookie + " d6:result2:oke"} }))
	reqs := []request{{name: "a"}, {name: "b", at: 30 * time.Minute}}
	// An hour after the start both are due, so neither waits.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var out strings.Builder
	if err := send(ctx, addr, reqs, 30*time.Second, time.Now().Add(-time.Hour), &out); err != nil || strings.Count(out.String(), "\n") != 2 {
		t.Errorf("send an hour after the start = %v with records\n%s; want both sent at once", err, out.String())
	}

	ctx, cancel = context.WithCancel(t.Context())
	w := &cancelOnWrite{cancel: cancel}
	done := make(chan error)
	go func() { done <- send(ctx, addr, reqs, 30*time.Second, time.Now(), w) }()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || strings.Count(w.String(), "\n") != 1 {
			t.Errorf("send canceled after a = %v with records\n%s; want context.Canceled and a's record only", err, w.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("send still waits for b 30 s after its context was canceled")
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
		append(with("-claim", "2b56ae6c-a273-4b82-a384-a0d5e5449128"), "-epoch", "bd84b48c13d892e0dfbd4010cffde4df", "-replay", g2Capture),
		append(with("-claim", "2b56ae6c-a273-4b82-a384-a0d5e5449128"), "-epoch", "bd84b48c13d892e0dfbd4010cffde4df", "-requests", "", "-replay", g2Capture, "-ng", "nohost"),
		append(with("-claim", "u"), "-call", "c"), with("-claim", ""), with("-epoch", ""), with("-epoch", strings.ToUpper(epoch))} {
		if code := run(t.Context(), args, &strings.Builder{}, &strings.Builder{}); code != 2 {
			t.Errorf("ngsend %q: exit status %d, want 2", args, code)
		}
	}
}

// g2Capture holds a G2 call's SIP and NG: Kamailio's offer, answer and
// delete to the gate at 10.77.0.11:16450, and the gate's replies.
const g2Capture = "../../g0b/testdata/g2-sip-ng.pcap"

func TestReplay(t *testing.T) {
	udps, _, err := capture.ReadUDP(g2Capture)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, u := range udps {
		if u.Dst.Port() == 16450 {
			want = append(want, string(u.Payload))
		}
	}
	cookies := make(chan string, 10)
	addr := gate(t, func(cookie string) []string {
		cookies <- cookie
		return []string{cookie + " d6:result5:error12:error-reason9:Claim UIDe"}
	})
	args := []string{"-ng", addr, "-replay", g2Capture, "-claim", "2b56ae6c-a273-4b82-a384-a0d5e5449128", "-epoch", "bd84b48c13d892e0dfbd4010cffde4df", "-timeout", "30s"}
	var out, errOut strings.Builder
	if code := run(t.Context(), args, &out, &errOut); code != 0 {
		t.Fatalf("exit status %d, stderr %q", code, errOut.String())
	}
	// The capture has only the first fragment of the gate's last reply.
	if !strings.Contains(errOut.String(), "has 1 fragments not put together") {
		t.Errorf("stderr %q, want the fragment that the capture lacks the rest of", errOut.String())
	}
	var got []string
	for l := range strings.Lines(out.String()) {
		var r record
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		cookie, _, _ := strings.Cut(string(r.Sent), " ")
		if r.Name != strconv.Itoa(len(got)+1) || <-cookies != cookie || !strings.HasPrefix(string(r.Reply), cookie+" ") {
			t.Errorf("record %s: sent %.40q, reply %q; want it named %d, at the gate and answered", r.Name, r.Sent, r.Reply, len(got)+1)
		}
		got = append(got, string(r.Sent))
	}
	if len(want) != 3 || !slices.Equal(got, want) {
		t.Errorf("sent %d requests, want the %d to the gate in the capture, unchanged and in order", len(got), len(want))
	}
	for i, other := range map[int]string{5: "2b56ae6c-a273-4b82-a384-a0d5e5449129", 7: "bd84b48c13d892e0dfbd4010cffde4d0"} {
		keys := slices.Clone(args)
		keys[i] = other
		if code := run(t.Context(), keys, &out, &errOut); code != 2 {
			t.Errorf("replay of %s %s, which the capture lacks: exit status %d, want 2", keys[i-1], other, code)
		}
	}

	b, err := os.ReadFile(g2Capture)
	if err != nil {
		t.Fatal(err)
	}
	args[3] = filepath.Join(t.TempDir(), "changed.pcap")
	// again is the capture with its first record, a 16-byte header and a
	// 967-byte frame, once more at the end, and its IPv4 total length over
	// the frame's.
	again := slices.Concat(b, b[24:24+16+967])
	again[len(b)+16+16] = 0xff
	for _, tc := range []struct {
		b    []byte
		want string
	}{
		{b[:len(b)-1550], "0 frames cut short, ends inside a record: true"},
		{again, "1 frames cut short, ends inside a record: false"},
	} {
		if err := os.WriteFile(args[3], tc.b, 0o644); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		errOut.Reset()
		if code := run(t.Context(), args, &out, &errOut); code != 2 || out.Len() != 0 || !strings.Contains(errOut.String(), tc.want) {
			t.Errorf("replay of an incomplete capture: exit status %d, records %q, stderr %q; want 2, none and %q", code, out.String(), errOut.String(), tc.want)
		}
	}
	// Every record again after the 24-byte file header, as if sent twice.
	twice := slices.Concat(b, b[24:])
	if err := os.WriteFile(args[3], twice, 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := run(t.Context(), args, &out, &errOut); code != 0 || strings.Count(out.String(), "\n") != len(want) || !strings.Contains(errOut.String(), "has 3 repeated requests") {
		t.Errorf("replay of requests captured twice: exit status %d, %d records, stderr %q; want 0, %d and 3 repeated", code, strings.Count(out.String(), "\n"), errOut.String(), len(want))
	}
	// The last request differs from its first copy after the cookie.
	cookie, _, _ := strings.Cut(want[2], " ")
	twice[bytes.LastIndex(twice, []byte(want[2]))+len(cookie)+1] = 'x'
	if err := os.WriteFile(args[3], twice, 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := run(t.Context(), args, &out, &errOut); code != 2 || out.Len() != 0 || !strings.Contains(errOut.String(), "two different requests with the cookie \""+cookie) {
		t.Errorf("replay of two requests with one cookie: exit status %d, records %q, stderr %q; want 2, none and the cookie", code, out.String(), errOut.String())
	}
}

// With -call only the requests of that call-id are sent.
func TestReplayCall(t *testing.T) {
	addr := gate(t, func(cookie string) []string { return []string{cookie + " d6:result2:oke"} })
	request := func(cookie, call string) []byte {
		return encode(cookie, []entry{{"call-id", call}, {"dra-claim-uid", "u"}, {"dra-relay-epoch", epoch}})
	}
	pcap := filepath.Join(t.TempDir(), "ng.pcap")
	to := netip.MustParseAddrPort("10.77.0.11:16450")
	var udps []capture.UDP
	for i, call := range []string{"c1", "dra-rollback:c1", "c2", "dra-rollback:c1"} {
		udps = append(udps, capture.UDP{At: time.Unix(int64(i), 0), Src: netip.MustParseAddrPort("10.77.0.10:2000"), Dst: to, Payload: request(strconv.Itoa(i), call)})
	}
	pcaptest.WriteUDP(t, pcap, udps)
	args := []string{"-ng", addr, "-replay", pcap, "-claim", "u", "-epoch", epoch, "-timeout", "30s", "-call"}
	for call, want := range map[string][]string{"dra-rollback:c1": {"1", "3"}, "c2": {"2"}, "c": nil} {
		var out, errOut strings.Builder
		code := run(t.Context(), append(args, call), &out, &errOut)
		var got []string
		for l := range strings.Lines(out.String()) {
			var r record
			if err := json.Unmarshal([]byte(l), &r); err != nil {
				t.Fatal(err)
			}
			cookie, _, _ := strings.Cut(string(r.Sent), " ")
			got = append(got, cookie)
		}
		if !slices.Equal(got, want) || (code == 0) != (want != nil) {
			t.Errorf("-call %s: exit status %d, sent cookies %q, want %q; stderr %q", call, code, got, want, errOut.String())
		}
	}
}
