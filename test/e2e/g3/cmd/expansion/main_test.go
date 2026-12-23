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
	"io"
	"maps"
	"os"
	"path/filepath"
	"testing"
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
	for _, args := range [][]string{nil, {t.TempDir()}, {t.TempDir(), "relay-3", "relay-4"}} {
		if got := run(args, io.Discard, io.Discard); got != 2 {
			t.Errorf("run(%q) = %d, want 2", args, got)
		}
	}
}

func TestMissingWatch(t *testing.T) {
	for name := range watches {
		files := maps.Clone(watches)
		delete(files, name)
		if got := run([]string{writeWatches(t, files), "relay-3"}, io.Discard, io.Discard); got != 1 {
			t.Errorf("run() without %s = %d, want 1", name, got)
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
