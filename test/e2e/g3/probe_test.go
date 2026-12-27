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
		{name: "a cut log", edit: func(dir string) {
			writeFile(t, filepath.Join(dir, "ua-d/out/rtp-in.tsv"), strings.TrimSuffix(packets(at(3), 100, "10.77.0.24:4000", "c"), "\n"))
		}, err: "probe 1: "},
		{name: "a UA that did not end", edit: func(dir string) {
			if err := os.Remove(filepath.Join(dir, "ua-c/out/exit-status")); err != nil {
				t.Fatal(err)
			}
		}, err: "probe 1: "},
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
