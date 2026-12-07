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

package labctl

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// upWith runs Up on h with the fake tools and the given phases.
func upWith(t *testing.T, h *fakeHost, o UpOptions, phases ...upPhase) (Env, *tools, error) {
	t.Helper()
	newHostReads(t, h)
	e := upEnv(h)
	tl := newTools(h)
	e.Exec = tl.exec
	forUp(t, phases...)
	_, err := Up(context.Background(), e, o)
	return e, tl, err
}

func TestUpBaseImageRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*testing.T, *fakeHost, *tools) string
		reason string
	}{
		"base image not pinned": {func(t *testing.T, _ *fakeHost, _ *tools) string {
			p := baseImage(t)
			baseImageSHA512 = strings.Repeat("0", 128)
			return p
		}, "not the pinned"},
		"base image unreadable": {func(t *testing.T, _ *fakeHost, _ *tools) string {
			return filepath.Join(t.TempDir(), "missing.qcow2")
		}, "the cached copy in ~/.cache/dra-voip-lab is used"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost(t)
			newHostReads(t, h)
			e := upEnv(h)
			tl := newTools(h)
			e.Exec = tl.exec
			base := tc.change(t, h, tl)
			forUp(t, upPhase{"boot-files", bootFiles})
			_, err := Up(context.Background(), e, UpOptions{BaseImage: base, VMUser: "dravoip"})
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("up: %v, want %s", err, tc.reason)
			}
			if strings.Contains(name, "base image") && slices.ContainsFunc(h.calls, func(c []string) bool { return c[0] == "sudo" && c[3] == "install" }) {
				t.Error("installed from an unchecked base image")
			}
		})
	}
}

func TestUpBaseImageDownload(t *testing.T) {
	for name, pinned := range map[string]bool{"pinned": true, "other": false} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			baseImage(t)
			if !pinned {
				baseImageSHA512 = strings.Repeat("0", 128)
			}
			h := newFakeHost(t)
			_, _, err := upWith(t, h, UpOptions{VMUser: "dravoip"}, upPhase{"boot-files", bootFiles})
			cached := filepath.Join(home, ".cache", "dra-voip-lab", lab.BaseImageName)
			_, statErr := os.Stat(cached)
			_, tmpErr := os.Stat(cached + ".download")
			if pinned != (err == nil) || pinned != (statErr == nil) || !errors.Is(tmpErr, fs.ErrNotExist) {
				t.Errorf("up %v, cached %v, temporary %v", err, statErr, tmpErr)
			}
			if !slices.ContainsFunc(h.calls, func(c []string) bool { return c[0] == "curl" && c[len(c)-1] == lab.BaseImageURL }) {
				t.Error("no download")
			}
		})
	}
}
