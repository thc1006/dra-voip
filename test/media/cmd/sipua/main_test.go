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
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/inject"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/sipua"
	"github.com/thc1006/dra-voip/test/media/tone"
)

// aCall is a -calls file of one call, whose trigger never comes.
const aCall = `{"one": [{"id": "call", "action": "invite", "to": "sip:ua-b@127.0.0.1", "file": "/none", "timeout": "10ms"}]}`

func TestUsage(t *testing.T) {
	script := filepath.Join(t.TempDir(), "script.json")
	if err := os.WriteFile(script, []byte(`[{"id": "end", "action": "bye"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(t.TempDir(), "calls.json")
	if err := os.WriteFile(calls, []byte(aCall), 0o644); err != nil {
		t.Fatal(err)
	}
	// with is a good command line with flag k set to v.
	with := func(k, v string) []string {
		args := []string{"-ua", "ua-a", "-addr", "127.0.0.1:0", "-proxy", "127.0.0.1:5060", "-tone", "0", "-out", t.TempDir(), "-rtp", "0", "-script", script}
		args[slices.Index(args, k)+1] = v
		return args
	}
	for _, args := range [][]string{nil, with("-ua", ""), with("-out", ""), with("-addr", "nohost"), with("-proxy", "nohost"),
		with("-tone", "4"), with("-tone", "-1"), with("-rtp", "65536"), with("-script", "/nonexistent"), append(with("-ua", "ua-a"), "extra"),
		append(with("-ua", "ua-a"), "-realm", "voip.test"), append(with("-ua", "ua-a"), "-password", "zq-secret"),
		append(with("-script", ""), "-calls", "/nonexistent"), append(with("-ua", "ua-a"), "-calls", calls),
		append(with("-script", ""), "-calls", calls, "-realm", "voip.test", "-password", "zq-secret")} {
		if code := run(t.Context(), args, &strings.Builder{}); code != 2 {
			t.Errorf("sipua %q: exit status %d, want 2", args, code)
		}
	}
}

func TestExitStatus(t *testing.T) {
	// args is a command line for a UA on loopback ports the system picks.
	args := func(out string, more ...string) []string {
		return append([]string{"-ua", "ua-a", "-addr", "127.0.0.1:0", "-proxy", "127.0.0.1:5060", "-tone", "0", "-out", out, "-rtp", "0"}, more...)
	}
	// A BYE with no call to end fails its step.
	script := filepath.Join(t.TempDir(), "script.json")
	if err := os.WriteFile(script, []byte(`[{"id": "end", "action": "bye"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	failed, stopped := t.TempDir(), t.TempDir()
	if code := run(t.Context(), args(failed, "-script", script), &strings.Builder{}); code != 1 {
		t.Errorf("sipua with a step not met: exit status %d, want 1", code)
	}
	// steps.jsonl cannot take the line of the step that was not met.
	full := t.TempDir()
	if err := os.Symlink("/dev/full", filepath.Join(full, "steps.jsonl")); err != nil {
		t.Fatal(err)
	}
	if code := run(t.Context(), args(full, "-script", script), &strings.Builder{}); code != 3 {
		t.Errorf("sipua with a log that lacks a line: exit status %d, want 3", code)
	}
	// With -calls each call has its files in a directory of its own.
	many, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls.json")
	if err := os.WriteFile(calls, []byte(aCall), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := run(t.Context(), args(many, "-calls", calls), &strings.Builder{}); code != 1 {
		t.Errorf("sipua with a call's step not met: exit status %d, want 1", code)
	}
	if b, err := os.ReadFile(filepath.Join(many, "one", "steps.jsonl")); err != nil || !strings.Contains(string(b), "/none not there") {
		t.Errorf("steps.jsonl of the call %q, %v; want its trigger not there", b, err)
	}
	for _, dir := range []string{many, filepath.Join(many, "one")} {
		if b, err := os.ReadFile(filepath.Join(dir, "exit-status")); err != nil || string(b) != "1\n" {
			t.Errorf("%s/exit-status %q, %v; want 1", dir, b, err)
		}
	}
	// A UA without a script waits for a call until it is stopped.
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan int, 1)
	go func() { done <- run(ctx, args(stopped), &strings.Builder{}) }()
	tick, end := time.NewTicker(10*time.Millisecond), time.After(30*time.Second)
	defer tick.Stop()
	for _, err := os.Stat(filepath.Join(stopped, "sip.log")); err != nil; _, err = os.Stat(filepath.Join(stopped, "sip.log")) {
		select {
		case <-tick.C:
		case <-end:
			t.Fatal("no sip.log after 30 s")
		}
	}
	cancel()
	if code := <-done; code != 0 {
		t.Errorf("sipua stopped while it waits: exit status %d, want 0", code)
	}
	for dir, want := range map[string]string{failed: "1\n", full: "3\n", stopped: "0\n"} {
		for _, name := range []string{"sip.log", "steps.jsonl", "rtp-out.tsv", "rtp-in.tsv", "recv.wav"} {
			if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
				t.Error(err)
			}
		}
		if b, err := os.ReadFile(filepath.Join(dir, "exit-status")); err != nil || string(b) != want {
			t.Errorf("exit-status %q, %v; want %q", b, err, want)
		}
	}
}

// A UA with a login registers as its -ua in the realm.
func TestLogin(t *testing.T) {
	peer, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	out, stderr := t.TempDir(), &strings.Builder{}
	done := make(chan int, 1)
	go func() {
		done <- run(t.Context(), []string{"-ua", "ua-a", "-addr", "127.0.0.1:0", "-proxy", peer.LocalAddr().String(), "-tone", "0", "-out", out, "-rtp", "0",
			"-realm", "voip.test", "-password", "zq-secret"}, stderr)
	}()
	ua := sipua.UA{Conn: peer, Log: io.Discard}
	reg, from, err := ua.Recv(30*time.Second, sipua.Is("REGISTER", false))
	if err != nil || reg.Get("to") != "<sip:ua-a@voip.test>" {
		t.Fatalf("got %+v, %v; want the REGISTER of ua-a@voip.test", reg, err)
	}
	if err := ua.Send(sipua.Reply(reg, "403 Forbidden", "b", "", ""), from); err != nil {
		t.Fatal(err)
	}
	if code := <-done; code != 1 || !strings.Contains(stderr.String(), "403 Forbidden") || strings.Contains(stderr.String(), "zq-secret") {
		t.Errorf("exit status %d, stderr %q; want 1 for the 403 and no password", code, stderr)
	}
}

func TestTone(t *testing.T) {
	peer, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	ua := sipua.UA{Conn: peer, Log: io.Discard}
	script := filepath.Join(t.TempDir(), "script.json")
	if err := os.WriteFile(script, []byte(`[{"id": "call", "action": "invite", "to": "sip:ua-b@127.0.0.1"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"-ua", "ua-a", "-addr", "127.0.0.1:0", "-proxy", peer.LocalAddr().String(), "-tone", "2", "-out", out,
			"-rtp", "0", "-script", script}, &strings.Builder{})
	}()
	// answer answers the next request of method with 200, and with an SDP
	// that takes RTP on the peer's port for an INVITE.
	answer := func(method string) {
		t.Helper()
		m, from, err := ua.Recv(30*time.Second, sipua.Is(method, false))
		if err != nil {
			t.Fatal(err)
		}
		sdp := ""
		if method == "INVITE" {
			sdp = strings.Replace(sipua.SDP("127.0.0.1"), "m=audio 4000 ", fmt.Sprintf("m=audio %d ", peer.LocalAddr().(*net.UDPAddr).Port), 1)
		}
		if err := ua.Send(sipua.Reply(m, "200 OK", "b", "<sip:ua-b@"+peer.LocalAddr().String()+">", sdp), from); err != nil {
			t.Fatal(err)
		}
	}
	answer("INVITE")
	tsv := filepath.Join(out, "rtp-out.tsv")
	tick, end := time.NewTicker(10*time.Millisecond), time.After(30*time.Second)
	defer tick.Stop()
	for b, _ := os.ReadFile(tsv); strings.Count(string(b), "\n") < 2; b, _ = os.ReadFile(tsv) {
		select {
		case <-tick.C:
		case <-end:
			t.Fatal("no RTP after 30 s")
		}
	}
	cancel()
	answer("BYE")
	if code := <-done; code != 0 {
		t.Errorf("exit status %d, want 0", code)
	}

	// The first frame is the UA's marker; the second is the tone alone.
	b, _ := os.ReadFile(tsv)
	pcmu := g711.Encode(nil, playfile.Build(playfile.Spec{UA: "ua-a", Freq: tone.Frequencies[2], Amplitude: g0a.ToneAmplitude, Seconds: 1}))
	for i, l := range strings.Split(string(b), "\n")[:2] {
		want := fmt.Sprintf("%x", sha256.Sum256(pcmu[i*inject.Samples:(i+1)*inject.Samples]))
		if f := strings.Split(l, "\t"); len(f) != 9 || f[8] != want {
			t.Errorf("line %d of rtp-out.tsv %q, want the payload SHA-256 %s of frame %d of tone 2's play file", i+1, f, want, i)
		}
	}
}
