//go:build e2e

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

package kind

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckInotify(t *testing.T) {
	for _, tc := range []struct {
		name, limit string // the file's content; "" for no file
		err         string // in the error
	}{
		{name: "the default of 128", limit: "128\n", err: "of at least 297, not 128"},
		{name: "the threshold", limit: "297\n"},
		{name: "one short", limit: "296\n", err: "not 296"},
		{name: "not a number", limit: "many\n", err: `parsing "many"`},
		{name: "no file", err: "no such file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "max_user_instances")
			if tc.limit != "" {
				if err := os.WriteFile(file, []byte(tc.limit), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			err := checkInotify(file)
			if tc.err == "" && err != nil || !strings.Contains(fmt.Sprint(err), tc.err) {
				t.Errorf("checkInotify(%q) = %v, want an error with %q", tc.limit, err, tc.err)
			}
		})
	}
}

// TestNewPoolInotify reads which pool NewPool makes with prebuilding asked
// for and the limit given.
func TestNewPoolInotify(t *testing.T) {
	for _, tc := range []struct {
		name, limit string
		on          bool
	}{
		{name: "below the need", limit: "128\n"},
		{name: "the need", limit: "297\n", on: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DRAVOIP_E2E_PREBUILD", "1")
			t.Setenv("CONTAINER_RUNTIME", "podman")
			file := filepath.Join(t.TempDir(), "max_user_instances")
			if err := os.WriteFile(file, []byte(tc.limit), 0o644); err != nil {
				t.Fatal(err)
			}
			if p := newPool(t, t.TempDir(), t.TempDir(), file); p.on != tc.on {
				t.Errorf("newPool() with limit %q prebuilds: %v, want %v", tc.limit, p.on, tc.on)
			}
		})
	}
}
