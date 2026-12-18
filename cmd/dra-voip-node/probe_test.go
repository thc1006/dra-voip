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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/publish"
)

func TestProbe(t *testing.T) {
	const pod = "7c0e2b1a"
	for _, c := range []struct {
		name   string
		phase  string // "" for no file
		answer func(w http.ResponseWriter)
		want   int
		says   string
	}{
		{name: "waiting", phase: "waiting\n", want: 0},
		{name: "holding", phase: "holding\n", answer: func(w http.ResponseWriter) { w.Header().Set(publish.PodHeader, pod) }, want: 0},
		{name: "another Pod's node answers", phase: "holding\n", answer: func(w http.ResponseWriter) { w.Header().Set(publish.PodHeader, "old") },
			want: 1, says: `answered for Pod "old"`},
		{name: "not ready", phase: "holding\n", answer: func(w http.ResponseWriter) {
			w.Header().Set(publish.PodHeader, pod)
			w.WriteHeader(http.StatusServiceUnavailable)
		}, want: 1, says: "503"},
		{name: "holding, nothing listens", phase: "holding\n", want: 1, says: "connection refused"},
		{name: "starting", phase: "starting\n", want: 1, says: `phase "starting"`},
		{name: "no phase yet", want: 1, says: "no such file"},
	} {
		t.Run(c.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "phase")
			if c.phase != "" {
				if err := os.WriteFile(file, []byte(c.phase), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if c.answer == nil || r.URL.Path != "/readyz" {
					t.Errorf("request %s", r.URL)
					return
				}
				c.answer(w)
			}))
			url := srv.URL + "/readyz"
			if c.answer == nil {
				srv.Close()
			} else {
				defer srv.Close()
			}
			old := readyzURL
			readyzURL = url
			t.Cleanup(func() { readyzURL = old })
			var stderr bytes.Buffer
			if got := run([]string{"probe", "--phase-file=" + file, "--pod-uid=" + pod}, &bytes.Buffer{}, &stderr); got != c.want || !strings.Contains(stderr.String(), c.says) {
				t.Errorf("probe = %d, %q; want %d saying %q", got, &stderr, c.want, c.says)
			}
		})
	}
}

func TestProbeUsage(t *testing.T) {
	t.Setenv("POD_UID", "")
	for _, args := range [][]string{{"probe"}, {"probe", "--phase-file=/x"}, {"probe", "--phase-file=/x", "--pod-uid=7c0e", "extra"}} {
		if got := run(args, &bytes.Buffer{}, &bytes.Buffer{}); got != 2 {
			t.Errorf("run(%q) = %d, want 2", args, got)
		}
	}
}
