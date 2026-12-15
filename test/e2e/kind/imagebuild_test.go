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

// fakeBuildRuntime is a runtime whose build adds a line to the file built
// and copies the file iid to its --iidfile, and whose image inspect prints
// the file ids/NAME:TAG.
const fakeBuildRuntime = `#!/bin/sh
d=$(dirname "$0")
case $1 in
build) echo build >>"$d/built"; exec cp "$d/iid" "$5" ;;
*) exec cat "$d/ids/${5##*/}" ;;
esac
`

func TestLoadImagesRefused(t *testing.T) {
	for _, tc := range []struct {
		name   string
		record string // the record's ID of voip-relay
		id     string // the runtime's; "-" for no image
		err    string
	}{
		{"another voip-relay under its tag", "id-relay", "other", `is image "other", not its record's "id-relay"`},
		{"no voip-relay in the runtime", "id-relay", "-", "voip-relay:t: exit status 1"},
		{"empty IDs", "", "", `is image "", not its record's ""`},
		{"only docker's prefix", "sha256:", "sha256:", `is image "", not its record's "sha256:"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, bin := t.TempDir(), t.TempDir()
			files := map[string]string{filepath.Join(bin, "podman"): fakePodman, filepath.Join(root, "hack", "kind", "cluster.sh"): fakeLoad,
				filepath.Join(bin, "ids", "dra-voip-node"): "id-node\n"}
			if tc.id != "-" {
				files[filepath.Join(bin, "ids", "voip-relay")] = tc.id + "\n"
			}
			writeFiles(t, files)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			recs := []ImageRecord{{Image: "localhost/dra-voip/dra-voip-node:t", ImageID: "id-node"}, {Image: "localhost/dra-voip/voip-relay:t", ImageID: tc.record}}
			_, err := LoadImages(t.Context(), root, "podman", "dravoip-g1-e2e", recs)
			if !strings.Contains(fmt.Sprint(err), tc.err) {
				t.Errorf("LoadImages() = %v, want an error with %q", err, tc.err)
			}
			if _, err := os.Stat(filepath.Join(root, "hack", "kind", "loaded")); err == nil {
				t.Error("LoadImages() ran cluster.sh load, want no load")
			}
		})
	}
}

func TestBuildImage(t *testing.T) {
	const image = "localhost/dra-voip/dra-voip-node:e2e"
	for _, tc := range []struct {
		name   string
		base   string // the runtime's ID of the base's tag
		iid    string // the build's
		tagged string // the runtime's ID of image's tag after the build
		built  string
		want   string
		err    string
	}{
		{name: "base and build as recorded", base: "sha256:id-base", iid: "sha256:id-new", tagged: "sha256:id-new",
			built: "build", want: image + "@digest"},
		{name: "another base under its tag", base: "other", err: `is image "other", not its record's "id-base"`},
		{name: "another image under the tag after the build", base: "id-base", iid: "id-new", tagged: "other",
			built: "build", err: `is image "other", not its record's "id-new"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, bin, ctx := t.TempDir(), t.TempDir(), t.TempDir()
			writeFiles(t, map[string]string{filepath.Join(bin, "podman"): fakeBuildRuntime, filepath.Join(root, "hack", "kind", "cluster.sh"): fakeLoad,
				filepath.Join(bin, "iid"): tc.iid + "\n", filepath.Join(bin, "ids", "dra-voip-node:base"): tc.base + "\n",
				filepath.Join(bin, "ids", "dra-voip-node:e2e"): tc.tagged + "\n"})
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			d, err := BuildImage(t.Context(), root, "podman", "dravoip-g1-e2e", ctx, image, ImageRecord{Image: "localhost/dra-voip/dra-voip-node:base", ImageID: "id-base"})
			if d != tc.want || !strings.Contains(fmt.Sprint(err), tc.err) {
				t.Errorf("BuildImage() = %q, %v, want %q, an error with %q", d, err, tc.want, tc.err)
			}
			built, _ := os.ReadFile(filepath.Join(bin, "built"))
			_, err = os.Stat(filepath.Join(root, "hack", "kind", "loaded"))
			if got := strings.TrimSpace(string(built)); got != tc.built || (err == nil) != (tc.want != "") {
				t.Errorf("BuildImage() built %q, loaded %v, want %q, %v", got, err == nil, tc.built, tc.want != "")
			}
		})
	}
}
