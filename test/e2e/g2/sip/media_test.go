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

package sip

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// ua-a's rtp-out.tsv and ua-b's rtp-in.tsv of six packets whose sequence
// numbers and timestamps wrap.
func fixture(t *testing.T) (out, in []Packet) {
	t.Helper()
	out, err := ReadPackets(filepath.Join("testdata", "media", "rtp-out.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	in, err = ReadPackets(filepath.Join("testdata", "media", "rtp-in.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	return out, in
}

func TestReadPackets(t *testing.T) {
	out, in := fixture(t)
	want := Packet{
		At:   time.Date(2026, 12, 19, 4, 0, 0, 23959000, time.UTC),
		From: netip.MustParseAddrPort("10.77.0.31:30002"),
		To:   netip.MustParseAddrPort("10.77.0.22:4000"),
		SSRC: 2864434397,
		Seq:  65535,
		Sum:  "e1dbadd789b6721b7b73ce1429d0733f0909163d7aaf56e898919c0cf563fa52",
	}
	if len(out) != 6 || len(in) != 6 || in[1] != want || !in[0].Marker || in[2].TS != 160 {
		t.Errorf("got %d and %d packets, the second received %+v; want 6, 6 and %+v", len(out), len(in), in[1], want)
	}
}

// TestReadCut reads logs with a broken line and a last one cut short.
func TestReadCut(t *testing.T) {
	for _, name := range []string{"media/rtp-in.tsv", "m13/ua-a/sip.log"} {
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.SplitAfter(strings.TrimSuffix(string(b), "\n"), "\n")
		lines[1] = "broken\n"
		path := filepath.Join(t.TempDir(), "log")
		if err := os.WriteFile(path, []byte(strings.Join(lines, "")), 0o644); err != nil {
			t.Fatal(err)
		}
		var n int
		if strings.HasSuffix(name, ".tsv") {
			var ps []Packet
			ps, err = ReadPackets(path)
			n = len(ps)
		} else {
			var ls []SIPLine
			ls, err = ReadSIPLog(path)
			n = len(ls)
		}
		if want := len(lines) - 2; n != want || err == nil || !strings.Contains(err.Error(), "line 2: ") || !strings.Contains(err.Error(), "is cut short") {
			t.Errorf("%s: read %d lines, error %v; want %d, and lines 2 and %d named", name, n, err, want, len(lines))
		}
	}
}

func TestArrivalGap(t *testing.T) {
	_, in := fixture(t)
	first, last := in[0].At, in[5].At
	late := slices.Clone(in)
	for i := 3; i < 6; i++ {
		late[i].At = late[i].At.Add(400 * time.Millisecond)
	}
	for _, c := range []struct {
		name     string
		in       []Packet
		from, to time.Time
		fail     bool
	}{
		{"whole call", in, first, last, false},
		{"300 ms after the last", in, first, last.Add(MaxGap), false},
		{"301 ms after the last", in, first, last.Add(MaxGap + time.Millisecond), true},
		{"301 ms before the first", in, first.Add(-MaxGap - time.Millisecond), last, true},
		{"400 ms gap", late, first, late[5].At, true},
		{"400 ms gap after the window", late, first, late[2].At, false},
	} {
		if err := ArrivalGap(c.in, c.from, c.to); (err != nil) != c.fail {
			t.Errorf("%s: got %v, want failure %t", c.name, err, c.fail)
		}
	}
}

func TestTransit(t *testing.T) {
	out, in := fixture(t)
	early := slices.Clone(in)
	early[4].At = out[4].At.Add(-2 * time.Millisecond)
	for _, c := range []struct {
		name       string
		in         []Packet
		bound, eps time.Duration
		fail       bool
	}{
		{"within the bound", in, 10 * time.Millisecond, 0, false},
		{"5.47 ms over 5 ms", in, 5 * time.Millisecond, 0, true},
		{"5.47 ms over 5 ms, clocks 1 ms apart", in, 5 * time.Millisecond, time.Millisecond, false},
		{"2 ms before sending, clocks 1 ms apart", early, 10 * time.Millisecond, time.Millisecond, true},
		{"2 ms before sending, clocks 3 ms apart", early, 10 * time.Millisecond, 3 * time.Millisecond, false},
	} {
		if err := Transit(out, c.in, c.bound, c.eps); (err != nil) != c.fail {
			t.Errorf("%s: got %v, want failure %t", c.name, err, c.fail)
		}
	}
}

func TestTransitUnpaired(t *testing.T) {
	out, in := fixture(t)
	other := slices.Clone(in)
	for i := range other {
		other[i].SSRC++
	}
	for _, in := range [][]Packet{nil, other} {
		if err := Transit(out, in, 10*time.Millisecond, 0); !errors.Is(err, ErrUnpaired) {
			t.Errorf("%d packets, none sent: got %v, want %v", len(in), err, ErrUnpaired)
		}
	}
}

func TestPayloadMatch(t *testing.T) {
	out, in := fixture(t)
	if err := Payloads(out, in); err != nil {
		t.Errorf("the fixture: %v", err)
	}
	for _, c := range []struct {
		name   string
		change func(p *Packet)
		want   string
	}{
		{"another payload", func(p *Packet) { p.Sum = in[0].Sum }, "sent with"},
		{"PCMA", func(p *Packet) { p.PT = 8 }, "sent with"},
		{"another sequence number", func(p *Packet) { p.Seq = 4 }, "never sent"},
		{"another timestamp", func(p *Packet) { p.TS = 800 }, "never sent"},
		{"another SSRC", func(p *Packet) { p.SSRC++ }, "never sent"},
	} {
		got := slices.Clone(in)
		c.change(&got[3])
		if err := Payloads(out, got); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error with %q", c.name, err, c.want)
		}
	}
}
