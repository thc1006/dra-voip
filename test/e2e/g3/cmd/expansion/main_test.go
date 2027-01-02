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
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g3"
)

const podAdded = `2026-12-22T01:00:00.2Z {"type":"ADDED","object":{"metadata":{"name":"relay-3","uid":"p3","resourceVersion":"2"}}}`

// watches are the watch files of a run that added relay-3.
var watches = map[string]string{
	"relays-watch.json": `2026-12-22T01:00:00.1Z {"type":"ADDED","object":{"metadata":{"name":"relay-3","uid":"r3","resourceVersion":"1"}}}`,
	"pods-watch.json": podAdded + `
2026-12-22T01:00:03.5Z {"type":"MODIFIED","object":{"metadata":{"name":"relay-3","uid":"p3","resourceVersion":"5"},` +
		`"status":{"conditions":[{"type":"Ready","status":"True"}]}}}`,
	"claims-watch.json": `2026-12-22T01:00:00.3Z {"type":"MODIFIED","object":{"metadata":{"name":"c3","uid":"c3","resourceVersion":"4",` +
		`"ownerReferences":[{"kind":"Pod","name":"relay-3","uid":"p3"}]},"status":{"allocation":{}}}}`,
}

// kubevoipWatches are the watch files of a run that added replica 2 of
// MediaRelay relay.
var kubevoipWatches = map[string]string{
	"mediarelays-watch.json": `2026-12-22T01:00:00Z {"type":"ADDED","object":{"metadata":{"name":"relay","uid":"m","resourceVersion":"1"},"spec":{"replicas":2}}}
2026-12-22T01:00:00.1Z {"type":"MODIFIED","object":{"metadata":{"name":"relay","uid":"m","resourceVersion":"5"},"spec":{"replicas":3}}}`,
	"deployments-watch.json": `2026-12-22T01:00:00Z {"type":"ADDED","object":{"metadata":{"name":"relay-rtpengine-1","uid":"d1","resourceVersion":"1"}}}
2026-12-22T01:00:15.2Z {"type":"ADDED","object":{"metadata":{"name":"relay-rtpengine-2","uid":"d2","resourceVersion":"2"}}}`,
	"endpointslices-watch.json": `2026-12-22T01:00:17.4Z {"type":"MODIFIED","object":{"metadata":{"name":"e2","uid":"e2","resourceVersion":"4",` +
		`"labels":{"kubernetes.io/service-name":"relay-rtpengine-2"}},"endpoints":[{"addresses":["10.244.1.9"],"conditions":{"ready":true}}]}}`,
	"pods-watch.json": `2026-12-22T01:00:17.3Z {"type":"MODIFIED","object":{"metadata":{"name":"relay-rtpengine-2-x","uid":"p2","resourceVersion":"3",` +
		`"labels":{"app.kubernetes.io/instance":"relay-2"}},"status":{"conditions":[{"type":"Ready","status":"True"}]}}}`,
}

// writeWatches returns a new directory with files.
func writeWatches(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, lines := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(lines+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{nil, {t.TempDir()}, {t.TempDir(), "relay-3", "relay-4"},
		{"-kubevoip", "x", t.TempDir(), "relay"}, {"-kubevoip", "-1", t.TempDir(), "relay"}, {"-baseline", "-kubevoip", "1", t.TempDir(), "relay"},
		{"-media", "10.77.0.11", t.TempDir(), "relay-3"}} {
		if got := run(args, io.Discard, io.Discard); got != 2 {
			t.Errorf("run(%q) = %d, want 2", args, got)
		}
	}
}

func TestMissingWatch(t *testing.T) {
	for _, tc := range []struct {
		flags   []string
		name    string
		watches map[string]string
	}{{nil, "relay-3", watches}, {[]string{"-kubevoip", "2"}, "relay", kubevoipWatches}} {
		for file := range tc.watches {
			files := maps.Clone(tc.watches)
			delete(files, file)
			args := append(slices.Clone(tc.flags), writeWatches(t, files), tc.name)
			if got := run(args, io.Discard, io.Discard); got != 1 {
				t.Errorf("run(%q) without %s = %d, want 1", args, file, got)
			}
		}
	}
}

func TestExpansion(t *testing.T) {
	notReady := maps.Clone(watches)
	notReady["pods-watch.json"] = podAdded
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"every step", watches, `{"accepted":"2026-12-22T01:00:00.1Z","allocated":"2026-12-22T01:00:00.3Z","ready":"2026-12-22T01:00:03.5Z"}`},
		{"not Ready", notReady, `{"accepted":"2026-12-22T01:00:00.1Z","allocated":"2026-12-22T01:00:00.3Z"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if got := run([]string{writeWatches(t, tc.files), "relay-3"}, &out, io.Discard); got != 0 {
				t.Fatalf("run() = %d, want 0", got)
			}
			if out.String() != tc.want+"\n" {
				t.Errorf("run() wrote %s, want %s", out.String(), tc.want)
			}
		})
	}
}

func TestKubeVoIPExpansion(t *testing.T) {
	dir := writeWatches(t, kubevoipWatches)
	for _, tc := range []struct {
		replica, want string
	}{
		{"2", `{"accepted":"2026-12-22T01:00:00.1Z","allocated":"2026-12-22T01:00:15.2Z","serving":"2026-12-22T01:00:17.4Z","ready":"2026-12-22T01:00:17.3Z"}`},
		{"1", `{"allocated":"2026-12-22T01:00:00Z"}`},
		{"0", `{}`},
	} {
		var out bytes.Buffer
		if got := run([]string{"-kubevoip", tc.replica, dir, "relay"}, &out, io.Discard); got != 0 {
			t.Fatalf("run(-kubevoip %s) = %d, want 0", tc.replica, got)
		}
		if out.String() != tc.want+"\n" {
			t.Errorf("run(-kubevoip %s) wrote %s, want %s", tc.replica, out.String(), tc.want)
		}
	}
}

func TestProbes(t *testing.T) {
	const steps = `{"accepted":"2026-12-22T01:00:00.1Z","allocated":"2026-12-22T01:00:00.3Z","ready":"2026-12-22T01:00:03.5Z"`
	const media = "10.77.0.11:20512-20767"
	line := func(ms int, to string, i int) string {
		at := time.Date(2026, 12, 22, 1, 0, 4, ms*int(time.Millisecond), time.UTC).Add(time.Duration(i) * 20 * time.Millisecond)
		return fmt.Sprintf("%s\t10.77.0.23:4000\t%s\t7\t%d\t0\t0\tfalse\t%064d\n", at.Format(time.RFC3339Nano), to, i, i)
	}
	var in, out, callIn, callOut strings.Builder
	for i := range 60 {
		callOut.WriteString(line(-5000, "10.77.0.11:20600", i))
		callIn.WriteString(line(-4750, "10.77.0.24:4000", i))
		out.WriteString(line(0, "10.77.0.11:20600", i))
		in.WriteString(line(250, "10.77.0.24:4000", i))
	}
	files := maps.Clone(watches)
	files["probes.tsv"] = "1\t2026-12-22T01:00:04Z"
	dir := writeWatches(t, files)
	for _, ua := range []string{"probes/1/ua-c", "probes/1/ua-d", "call/ua-a", "call/ua-b"} {
		d := filepath.Join(dir, ua, "out")
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		for f, s := range map[string]string{"rtp-in.tsv": in.String(), "rtp-out.tsv": out.String(), "exit-status": "0\n"} {
			switch {
			case strings.HasPrefix(ua, "probes"):
			case f == "rtp-in.tsv":
				s = callIn.String()
			case f == "rtp-out.tsv":
				s = callOut.String()
			}
			if err := os.WriteFile(filepath.Join(d, f), []byte(s), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "call", "until"), []byte("2026-12-22T01:00:01Z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if rc := run([]string{"-media", media, dir, "relay-3"}, &got, io.Discard); rc != 0 {
		t.Errorf("run(-media) = %d, want 0", rc)
	}
	want := steps + `,"probe":"2026-12-22T01:00:04.25Z","first":"2026-12-22T01:00:04.25Z",` +
		`"probes":[{"name":"1","start":"2026-12-22T01:00:04Z","passed":"2026-12-22T01:00:04.25Z","to":["10.77.0.11:20600","10.77.0.11:20600"]}]}` + "\n"
	if got.String() != want {
		t.Errorf("run(-media) wrote %s, want %s", got.String(), want)
	}
	got.Reset()
	// Each got the last of the other's media at 0.43 s, and the call ended at 1 s.
	wantGaps := `,"gaps":[{"from":"ua-a","start":"2026-12-22T01:00:00.43Z","end":"2026-12-22T01:00:01Z"},` +
		`{"from":"ua-b","start":"2026-12-22T01:00:00.43Z","end":"2026-12-22T01:00:01Z"}]}` + "\n"
	if rc := run([]string{"-call", "call", dir, "relay-3"}, &got, io.Discard); rc != 0 || got.String() != steps+wantGaps {
		t.Errorf("run(-call) = %d and wrote %s, want 0 and %s%s", rc, got.String(), steps, wantGaps)
	}
	checkWritten(t, dir, "dra", media, "-media", media, "-call", "call", "DIR", "relay-3")
	got.Reset()
	if rc := run([]string{"-call", "none", dir, "relay-3"}, &got, io.Discard); rc != 1 || got.String() != steps+"}\n" {
		t.Errorf("run(-call) without the call = %d and wrote %s, want 1 and %s}", rc, got.String(), steps)
	}
	got.Reset()
	if rc := run([]string{"-call", "call", dir, "relay-4"}, &got, io.Discard); rc != 1 || got.String() != "{}\n" {
		t.Errorf("run(-call) without the request = %d and wrote %s, want 1 and {}", rc, got.String())
	}
	got.Reset()
	if rc := run([]string{"-since", "2026-12-22T01:00:00.1Z", "-call", "call", dir}, &got, io.Discard); rc != 0 || got.String() != `{"since":"2026-12-22T01:00:00.1Z"`+wantGaps {
		t.Errorf("run(-since) = %d and wrote %s, want 0 and %s", rc, got.String(), wantGaps)
	}
	for _, args := range [][]string{{"-since", "x", "-call", "call", dir}, {"-since", "2026-12-22T01:00:00.1Z", dir}, {"-since", "2026-12-22T01:00:00.1Z", "-call", "call", dir, "relay-3"}} {
		if rc := run(args, io.Discard, io.Discard); rc != 2 {
			t.Errorf("run(%q) = %d, want 2", args, rc)
		}
	}
	if err := os.Remove(filepath.Join(dir, "probes", "1", "ua-d", "out", "exit-status")); err != nil {
		t.Fatal(err)
	}
	got.Reset()
	want = steps + `,"probes":[{"name":"1","start":"2026-12-22T01:00:04Z","unread":true}]}` + "\n"
	if rc := run([]string{"-media", media, dir, "relay-3"}, &got, io.Discard); rc != 1 || got.String() != want {
		t.Errorf("run(-media) without a UA's exit-status = %d and wrote %s, want 1 and %s", rc, got.String(), want)
	}
}

// checkWritten copies dir to a run of arm with media as its added-media, has
// run write expansion.json from args there, in which DIR is the run's
// directory, and wants g3.CheckExpansion to find that file right and a changed
// one wrong. It returns the run's directory.
func checkWritten(t *testing.T, dir, arm, media string, args ...string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), arm)
	if err := os.CopyFS(out, os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	if media != "" {
		writeLine(t, filepath.Join(out, "added-media"), media)
	}
	args[slices.Index(args, "DIR")] = out
	var b bytes.Buffer
	run(args, &b, io.Discard)
	file, line := filepath.Join(out, "expansion.json"), strings.TrimSuffix(b.String(), "\n")
	writeLine(t, file, strings.Replace(line, "Z", "1Z", 1))
	if err := g3.CheckExpansion(out); err == nil {
		t.Errorf("CheckExpansion finds no fault in a changed time of %s", arm)
	}
	writeLine(t, file, line)
	if err := g3.CheckExpansion(out); err != nil {
		t.Errorf("CheckExpansion of %s = %v, want nil", line, err)
	}
	return out
}

func writeLine(t *testing.T, file, line string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The steps of each arm are read as its driver had them read, also when the
// call or a probe could not be.
func TestCheckExpansion(t *testing.T) {
	baseline := maps.Clone(watches)
	delete(baseline, "claims-watch.json")
	baseline["pods-watch.json"] = strings.Replace(podAdded, `"uid":"p3",`, `"uid":"p3","annotations":{"dra.voip/block":"b3"},`, 1)
	checkWritten(t, writeWatches(t, baseline), "baseline", "", "-baseline", "-call", "call", "DIR", "relay-3")
	checkWritten(t, writeWatches(t, kubevoipWatches), "kubevoip-widen", "", "-kubevoip", "2", "-call", "call", "DIR", "relay")
	checkWritten(t, writeWatches(t, kubevoipWatches), "kubevoip-replicas", "", "-kubevoip", "2", "-call", "call", "DIR", "relay")
	probes := maps.Clone(watches)
	probes["probes.tsv"] = "1\t2026-12-22T01:00:04Z"
	dir := checkWritten(t, writeWatches(t, probes), "dra", "10.77.0.11:1-2", "-media", "10.77.0.11:1-2", "-call", "call", "DIR", "relay-3")

	writeLine(t, filepath.Join(dir, "added-media"), "10.77.0.11")
	if err := g3.CheckExpansion(dir); err == nil {
		t.Error("CheckExpansion takes an added-media without ports")
	}
	other := writeWatches(t, watches)
	writeLine(t, filepath.Join(other, "expansion.json"), "{}")
	if err := g3.CheckExpansion(other); err == nil || !strings.Contains(err.Error(), "no arm") {
		t.Errorf("CheckExpansion of a directory without an arm's name = %v, want that", err)
	}
}
