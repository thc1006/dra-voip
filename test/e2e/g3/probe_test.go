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

package g3

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// packets is a sipua log of n packets, 20 ms apart from from on, sent to
// to with the payloads of voice.
func packets(from time.Time, n int, to, voice string) string {
	var b strings.Builder
	for i := range n {
		_, _ = fmt.Fprintf(&b, "%s\t10.77.0.23:4000\t%s\t7\t%d\t%d\t0\tfalse\t%s%063d\n",
			from.Add(time.Duration(i)*20*time.Millisecond).Format(time.RFC3339Nano), to, i, i*160, voice, i)
	}
	return b.String()
}

// writeProbe writes the logs of a probe call into dir: the caller hears
// the callee from callerHears on, the callee the caller from calleeHears.
func writeProbe(t *testing.T, dir, relay string, callerHears, calleeHears time.Time, n int) {
	t.Helper()
	for f, s := range map[string]string{
		"ua-c/out/rtp-out.tsv": packets(at(0), 100, relay, "c"), "ua-d/out/rtp-out.tsv": packets(at(0), 100, relay, "d"),
		"ua-c/out/rtp-in.tsv": packets(callerHears, n, "10.77.0.23:4000", "d"), "ua-d/out/rtp-in.tsv": packets(calleeHears, 100, "10.77.0.24:4000", "c"),
		"ua-c/out/exit-status": "0\n", "ua-d/out/exit-status": "0\n",
	} {
		writeFile(t, filepath.Join(dir, f), s)
	}
}

func writeFile(t *testing.T, file, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadProbes(t *testing.T) {
	const relay = "10.77.0.11:20512"
	to := [2]netip.AddrPort{netip.MustParseAddrPort(relay), netip.MustParseAddrPort(relay)}
	unread := []Probe{{Name: "1", Start: at(1), Unread: true}}
	for _, tc := range []struct {
		name string
		edit func(dir string)
		list string // probes.tsv, one call when empty
		want []Probe
		err  string
	}{
		{name: "both hear", want: []Probe{{Name: "1", Start: at(1), Passed: at(3), To: to}}},
		{name: "the caller hears last", edit: func(dir string) { writeProbe(t, dir, relay, at(4), at(3), 100) },
			want: []Probe{{Name: "1", Start: at(1), Passed: at(4), To: to}}},
		{name: "one hears less than a second", edit: func(dir string) { writeProbe(t, dir, relay, at(2), at(3), probeFrames-1) },
			want: []Probe{{Name: "1", Start: at(1), To: to}}},
		{name: "one hears another call", edit: func(dir string) {
			writeFile(t, filepath.Join(dir, "ua-d/out/rtp-in.tsv"), packets(at(3), 100, "10.77.0.24:4000", "e"))
		}, want: []Probe{{Name: "1", Start: at(1), To: to}}},
		{name: "one hears one packet again and again", edit: func(dir string) {
			writeFile(t, filepath.Join(dir, "ua-d/out/rtp-in.tsv"), strings.Repeat(packets(at(3), 1, "10.77.0.24:4000", "c"), 100))
		}, want: []Probe{{Name: "1", Start: at(1), To: to}}},
		{name: "no media", edit: func(dir string) {
			for _, f := range []string{"ua-c/out/rtp-in.tsv", "ua-c/out/rtp-out.tsv", "ua-d/out/rtp-in.tsv", "ua-d/out/rtp-out.tsv"} {
				writeFile(t, filepath.Join(dir, f), "")
			}
		}, want: []Probe{{Name: "1", Start: at(1)}}},
		{name: "one sends to another relay", edit: func(dir string) {
			b, err := os.ReadFile(filepath.Join(dir, "ua-d/out/rtp-out.tsv"))
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(dir, "ua-d/out/rtp-out.tsv"), strings.ReplaceAll(string(b), relay, "10.77.0.12:20600"))
		}, want: []Probe{{Name: "1", Start: at(1), Passed: at(3), To: [2]netip.AddrPort{to[0], netip.MustParseAddrPort("10.77.0.12:20600")}}}},
		{name: "a cut log", edit: func(dir string) {
			writeFile(t, filepath.Join(dir, "ua-d/out/rtp-in.tsv"), strings.TrimSuffix(packets(at(3), 100, "10.77.0.24:4000", "c"), "\n"))
		}, want: unread, err: "probe 1: "},
		{name: "a UA that did not end", edit: func(dir string) {
			if err := os.Remove(filepath.Join(dir, "ua-c/out/exit-status")); err != nil {
				t.Fatal(err)
			}
		}, want: unread, err: "probe 1: "},
		{name: "a UA whose log lacks a line", edit: func(dir string) {
			writeFile(t, filepath.Join(dir, "ua-d/out/exit-status"), "3\n")
		}, want: unread, err: "probe 1: "},
		{name: "a UA with an empty exit-status", edit: func(dir string) {
			writeFile(t, filepath.Join(dir, "ua-d/out/exit-status"), "")
		}, want: unread, err: "probe 1: "},
		{name: "a UA with a step not met", edit: func(dir string) {
			writeFile(t, filepath.Join(dir, "ua-d/out/exit-status"), "1\n")
		}, want: []Probe{{Name: "1", Start: at(1), Passed: at(3), To: to}}},
		{name: "passed before it was placed", edit: func(dir string) { writeProbe(t, dir, relay, at(0.5), at(0.5), 100) }, want: unread, err: "before it was placed"},
		{name: "a UA whose clock is behind", edit: func(dir string) {
			writeFile(t, filepath.Join(dir, "ua-d/out/rtp-out.tsv"), packets(at(3), 100, relay, "d"))
		}, want: unread, err: "clocks do not agree"},
		{name: "a list of none", list: "none", err: "lists no call"},
		{name: "a cut list", list: "1\t" + at(1).Format(time.RFC3339Nano) + "\n2\t" + at(2).Format(time.RFC3339Nano), err: "is not a name and a time",
			want: []Probe{{Name: "1", Start: at(1), Passed: at(3), To: to}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			call := filepath.Join(dir, "probes", "1")
			writeProbe(t, call, relay, at(2), at(3), 100)
			if tc.edit != nil {
				tc.edit(call)
			}
			list := tc.list
			if list == "" {
				list = "1\t" + at(1).Format(time.RFC3339Nano) + "\n"
			}
			if list == "none" {
				list = ""
			}
			writeFile(t, filepath.Join(dir, "probes.tsv"), list)
			got, err := ReadProbes(dir)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ReadProbes = %+v, want %+v", got, tc.want)
			}
			if err == nil && tc.err != "" || err != nil && (tc.err == "" || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("ReadProbes: %v, want an error with %q", err, tc.err)
			}
		})
	}
}

func TestCallGaps(t *testing.T) {
	const relay, a, b = "10.77.0.11:20512", "10.77.0.21:4000", "10.77.0.22:4000"
	// Each UA sends for 2 s from at(0), and the call ends with that.
	files := map[string]string{"ua-a/out/rtp-out.tsv": packets(at(0), 100, relay, "a"), "ua-b/out/rtp-out.tsv": packets(at(0), 100, relay, "b"),
		"ua-a/out/rtp-in.tsv": packets(at(0), 100, a, "b"), "ua-b/out/rtp-in.tsv": packets(at(0), 100, b, "a"),
		"ua-a/out/exit-status": "0\n", "ua-b/out/exit-status": "0\n", "until": at(1.98).Format(time.RFC3339Nano) + "\n"}
	lines := func(s string, from, to int) string { return strings.Join(strings.SplitAfter(s, "\n")[from:to], "") }
	in, inA, outA, outB := files["ua-b/out/rtp-in.tsv"], files["ua-a/out/rtp-in.tsv"], files["ua-a/out/rtp-out.tsv"], files["ua-b/out/rtp-out.tsv"]
	ms := func(d int) time.Time { return at(0).Add(time.Duration(d) * time.Millisecond) }
	for _, tc := range []struct {
		name       string
		in         string // what ua-b got
		since      time.Time
		start, end time.Time // of the gap from ua-a
	}{
		{"a gap", lines(in, 0, 50) + lines(in, 70, 100), ms(500), ms(980), ms(1400)},
		{"a gap before the request", lines(in, 0, 10) + lines(in, 40, 100), ms(1000), ms(1000), ms(1020)},
		{"a gap over the request", lines(in, 0, 20) + lines(in, 40, 100), ms(500), ms(500), ms(800)},
		{"no more media", lines(in, 0, 50), ms(500), ms(980), ms(1980)},
		{"another call's media in the gap", lines(in, 0, 50) + lines(packets(at(0), 100, b, "x"), 50, 70) + lines(in, 70, 100), ms(500), ms(980), ms(1400)},
		{"media after the end", lines(in, 0, 50) + packets(ms(3000), 100, b, "a"), ms(500), ms(980), ms(1980)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for f, s := range files {
				writeFile(t, filepath.Join(dir, f), s)
			}
			writeFile(t, filepath.Join(dir, "ua-b/out/rtp-in.tsv"), tc.in)
			got, err := CallGaps(dir, tc.since)
			if err != nil {
				t.Fatal(err)
			}
			want := Gap{From: "ua-a", Start: tc.start, End: tc.end}
			if len(got) != 2 || got[0] != want || got[1].From != "ua-b" || got[1].End.Sub(got[1].Start) != 20*time.Millisecond {
				t.Errorf("CallGaps = %+v, want %+v and 20 ms from ua-b", got, want)
			}
		})
	}
	for _, tc := range []struct {
		name string
		edit map[string]string
		want string // each direction's sender and gap in ms
		err  string // "" for none
	}{
		{"ended early, a step not met", map[string]string{"ua-a/out/rtp-out.tsv": lines(outA, 0, 55), "ua-b/out/rtp-in.tsv": lines(in, 0, 55),
			"ua-b/out/rtp-out.tsv": lines(outB, 0, 55), "ua-a/out/rtp-in.tsv": lines(inA, 0, 55), "ua-a/out/exit-status": "1\n"}, "ua-a 900 ua-b 900", ""},
		{"a UA that ended early", map[string]string{"ua-a/out/rtp-out.tsv": lines(outA, 0, 55), "ua-b/out/rtp-in.tsv": lines(in, 0, 55)}, "ua-a 900 ua-b 20", ""},
		{"ua-b's clock ahead", map[string]string{"ua-b/out/rtp-in.tsv": packets(at(2), 100, b, "a"), "ua-b/out/rtp-out.tsv": packets(at(2), 100, relay, "b")}, "", "clocks do not agree"},
		{"a log cut in a line", map[string]string{"ua-b/out/rtp-in.tsv": strings.TrimSuffix(in, "\n")}, "ua-b 20", "the media from ua-a: "},
		{"a log that lacks lines", map[string]string{"ua-b/out/rtp-in.tsv": lines(in, 0, 40), "ua-b/out/exit-status": "3\n"}, "", "the logs may lack lines"},
		{"one UA silent at the request", map[string]string{"ua-a/out/rtp-out.tsv": lines(outA, 60, 100)}, "ua-b 20", "the media from ua-a: none had arrived"},
		{"ended before the request", map[string]string{"ua-a/out/rtp-out.tsv": lines(outA, 0, 10), "ua-b/out/rtp-in.tsv": lines(in, 0, 10),
			"ua-b/out/rtp-out.tsv": lines(outB, 0, 10), "ua-a/out/rtp-in.tsv": lines(inA, 0, 10), "ua-a/out/exit-status": "1\n"}, "", "had stopped at"},
		{"stopped before the request, and a gap after", map[string]string{"ua-b/out/rtp-in.tsv": lines(in, 0, 9) + lines(in, 40, 50) + lines(in, 70, 100)},
			"ua-a 420 ua-b 20", "the media from ua-a had stopped at"},
		{"nothing sent", map[string]string{"ua-a/out/rtp-out.tsv": ""}, "ua-b 20", "the media from ua-a: none had arrived"},
		{"nothing arrived until after the request", map[string]string{"ua-b/out/rtp-in.tsv": lines(in, 60, 100)}, "ua-b 20", "the media from ua-a: none had arrived"},
		{"no end, ua-a ended first", map[string]string{"until": "", "ua-a/out/rtp-out.tsv": lines(outA, 0, 55), "ua-b/out/rtp-in.tsv": lines(in, 0, 55),
			"ua-a/out/rtp-in.tsv": lines(inA, 0, 55)}, "ua-a 20 ua-b 20", "parsing time"},
		{"no end, a gap", map[string]string{"until": "", "ua-b/out/rtp-in.tsv": lines(in, 0, 50) + lines(in, 70, 100)}, "ua-a 420 ua-b 20", "parsing time"},
		{"an end before the request", map[string]string{"until": ms(400).Format(time.RFC3339Nano) + "\n"}, "ua-a 0 ua-b 0", "not after"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for f, s := range files {
				writeFile(t, filepath.Join(dir, f), s)
			}
			for f, s := range tc.edit {
				writeFile(t, filepath.Join(dir, f), s)
			}
			gs, err := CallGaps(dir, ms(500))
			var got []string
			for _, g := range gs {
				got = append(got, fmt.Sprintf("%s %d", g.From, g.End.Sub(g.Start).Milliseconds()))
			}
			if strings.Join(got, " ") != tc.want || err == nil && tc.err != "" || err != nil && (tc.err == "" || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("CallGaps = %q, %v; want %q and an error with %q", got, err, tc.want, tc.err)
			}
		})
	}
}

func TestAddProbes(t *testing.T) {
	media, err := ParseMedia("10.77.0.11:20512-20767")
	if err != nil {
		t.Fatal(err)
	}
	probe := func(start, passed float64, to, back string) Probe {
		p := Probe{Start: at(start), To: [2]netip.AddrPort{netip.MustParseAddrPort(to), netip.MustParseAddrPort(back)}}
		if passed > 0 {
			p.Passed = at(passed)
		}
		return p
	}
	unread := func(start float64) Probe { return Probe{Start: at(start), Unread: true} }
	const added, end, old, over = "10.77.0.11:20512", "10.77.0.11:20767", "10.77.0.11:20511", "10.77.0.11:20768"
	for _, tc := range []struct {
		name          string
		accepted      time.Time
		probes        []Probe
		probed, first time.Time
	}{
		{"through an old relay, then the new one", at(2), []Probe{probe(1, 2.5, added, added), probe(3, 0, added, added), probe(4, 5, old, old),
			probe(6, 7, added, end), probe(8, 9, added, added)}, at(5), at(7)},
		{"past the range", at(2), []Probe{probe(3, 4, over, over)}, at(4), time.Time{}},
		{"one side on another relay", at(2), []Probe{probe(3, 4, added, old)}, at(4), time.Time{}},
		{"the other side on another relay", at(2), []Probe{probe(3, 4, old, added)}, at(4), time.Time{}},
		{"on another node", at(2), []Probe{probe(3, 4, "10.77.0.12:20512", "10.77.0.12:20512")}, at(4), time.Time{}},
		{"one unread before the first to pass", at(2), []Probe{unread(3), probe(4, 5, added, added)}, time.Time{}, time.Time{}},
		{"one unread before the first through the new relay", at(2), []Probe{probe(3, 4, old, old), unread(5), probe(6, 7, added, added)}, at(4), time.Time{}},
		{"one unread before the request", at(2), []Probe{unread(1), probe(3, 4, added, added)}, at(4), at(4)},
		{"no request seen", time.Time{}, []Probe{probe(3, 4, added, added)}, time.Time{}, time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := Expansion{Accepted: tc.accepted}
			e.AddProbes(tc.probes, media)
			if want := (Expansion{Accepted: tc.accepted, Probe: tc.probed, First: tc.first}); e != want {
				t.Errorf("AddProbes gave %+v, want %+v", e, want)
			}
		})
	}
}

func TestParseMedia(t *testing.T) {
	for _, s := range []string{"", "10.77.0.11", "10.77.0.11:20512", "10.77.0.11:20512-", "10.77.0.11:20512-70000", "10.77.0.11:20767-20512", "relay:1-2"} {
		if m, err := ParseMedia(s); err == nil {
			t.Errorf("ParseMedia(%q) = %+v, want an error", s, m)
		}
	}
}
