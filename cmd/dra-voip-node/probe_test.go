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
		from   string // the Pod that answers
		status int    // 0 if nothing listens
		record string // the Pod's handover record
		want   int
		says   string
	}{
		{"ready", pod, http.StatusOK, "", 0, ""},
		{"another Pod's node answers", "old", http.StatusOK, "", 1, `answered for Pod "old"`},
		{"a node without a handover answers", "", http.StatusOK, "", 1, `answered for Pod ""`},
		{"not ready", pod, http.StatusServiceUnavailable, "", 1, "503"},
		{"nothing listens", "", 0, "", 1, "connection refused"},
		{"stands by", "new", http.StatusOK, `{"phase":"yielded","standby":true}`, 0, ""},
		{"yielded and was never ready", "new", http.StatusOK, `{"phase":"yielded"}`, 1, `answered for Pod "new"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/readyz" {
					t.Errorf("request %s", r.URL)
				}
				if c.from != "" {
					w.Header().Set(publish.PodHeader, c.from)
				}
				w.WriteHeader(c.status)
			}))
			defer srv.Close()
			if c.status == 0 {
				srv.Close()
			}
			defer func(old string) { readyzURL = old }(readyzURL)
			readyzURL = srv.URL + "/readyz"
			dir := t.TempDir()
			if c.record != "" {
				if err := os.WriteFile(filepath.Join(dir, "handover.json"), []byte(c.record), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var stderr bytes.Buffer
			if got := run([]string{"probe", "--pod-uid=" + pod, "--handover-dir=" + dir}, &bytes.Buffer{}, &stderr); got != c.want || !strings.Contains(stderr.String(), c.says) {
				t.Errorf("probe = %d, %q; want %d saying %q", got, &stderr, c.want, c.says)
			}
		})
	}
}

func TestProbeUsage(t *testing.T) {
	t.Setenv("POD_UID", "")
	for _, args := range [][]string{{"probe", "--handover-dir=/d"}, {"probe", "--pod-uid=7c0e"}, {"probe", "--pod-uid=7c0e", "--handover-dir=/d", "extra"}, {"probe", "--no-such"}} {
		if got := run(args, &bytes.Buffer{}, &bytes.Buffer{}); got != 2 {
			t.Errorf("run(%q) = %d, want 2", args, got)
		}
	}
}
