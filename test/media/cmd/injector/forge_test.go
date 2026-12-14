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
	"encoding/binary"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/srtp"
)

func TestForgeries(t *testing.T) {
	// The relay's last packet had sequence 65535 and timestamp 2^32-80.
	pkts := forgeries(0xdeadbeef, 65535, 1<<32-80, 643, 8192, 3)
	for i, want := range []struct {
		seq uint16
		ts  uint32
	}{{0, 80}, {1, 240}, {2, 400}} {
		p := pkts[i]
		if p[1] != 0 || binary.BigEndian.Uint16(p[2:]) != want.seq || binary.BigEndian.Uint32(p[4:]) != want.ts || binary.BigEndian.Uint32(p[8:]) != 0xdeadbeef || len(p) != 12+160 {
			t.Errorf("packet %d header % x, want seq %d ts %d, no marker", i, p[:12], want.seq, want.ts)
		}
	}
}

func TestProtect(t *testing.T) {
	key, call := bytes.Repeat([]byte{1}, srtp.KeyLen), bytes.Repeat([]byte{2}, srtp.KeyLen)
	pkts := forgeries(0xdeadbeef, 7, 1600, 643, 8192, 2)
	out, err := protect(pkts, key)
	if err != nil {
		t.Fatal(err)
	}
	mine, _ := srtp.New(key)
	theirs, _ := srtp.New(call)
	for i, p := range out {
		if got, err := mine.Unprotect(p, 0); err != nil || !bytes.Equal(got, pkts[i]) {
			t.Errorf("packet %d under the tool's key: %x, %v; want %x", i, got, err, pkts[i])
		}
		if got, err := theirs.Unprotect(p, 0); err == nil || err.Error() != "SRTP authentication failed" {
			t.Errorf("packet %d under the call's key: %x, %v; want SRTP authentication failed", i, got, err)
		}
	}
}

func TestStream(t *testing.T) {
	plain := forgeries(0xdeadbeef, 7, 1600, 643, 8192, 2)
	if got, err := stream(0xdeadbeef, 7, 1600, 643, 8192, 2, false); err != nil || !slices.EqualFunc(got, plain, bytes.Equal) {
		t.Errorf("stream without -wrong-key = %x, %v; want the RTP forgeries %x", got, err, plain)
	}
	got, err := stream(0xdeadbeef, 7, 1600, 643, 8192, 2, true)
	if err != nil || len(got) != len(plain) {
		t.Fatalf("stream with -wrong-key = %d packets, %v; want %d", len(got), err, len(plain))
	}
	for i, p := range got {
		if len(p) != len(plain[i])+srtp.TagLen || !bytes.Equal(p[:12], plain[i][:12]) || bytes.Equal(p[12:len(plain[i])], plain[i][12:]) {
			t.Errorf("packet %d with -wrong-key: %x; want the RTP packet %x encrypted, with a tag", i, p, plain[i])
		}
	}
}

func TestForgeUsage(t *testing.T) {
	ok := []string{"forge", "-from", "10.77.10.11:20004", "-to", "10.77.10.22:4000", "-ssrc", "1", "-seq", "2", "-ts", "3", "-duration", "1s"}
	for _, bad := range [][]string{
		{"-from", "x"}, {"-to", "x"}, {"-ssrc", "-1"}, {"-seq", "65536"}, {"-ts", "4294967296"}, {"-duration", "30ms"},
		{"-from", "[fd00::1]:1"}, {"extra"},
	} {
		args := append(append([]string{}, ok...), bad...)
		if code := run(context.Background(), args, &strings.Builder{}, &strings.Builder{}); code != 2 {
			t.Errorf("injector %q: exit status %d, want 2", args, code)
		}
	}
	// Each of -ssrc, -seq and -ts left out.
	for i := 5; i <= 9; i += 2 {
		args := slices.Delete(slices.Clone(ok), i, i+2)
		if code := run(context.Background(), args, &strings.Builder{}, &strings.Builder{}); code != 2 {
			t.Errorf("injector %q: exit status %d, want 2", args, code)
		}
	}
}
