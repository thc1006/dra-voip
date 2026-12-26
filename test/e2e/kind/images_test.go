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
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/g0a"
)

// fakePodman prints, as an image's ID, the file ids/NAME of its directory.
const fakePodman = `#!/bin/sh
n=${5##*/}
exec cat "$(dirname "$0")/ids/${n%%:*}"
`

// fakeBuild is a build-images.sh that only writes the names it is given in
// one run, so that a second run loses those of the first.
const fakeBuild = `#!/bin/sh
echo "$*" >"$(dirname "$0")/built"
`

// TestImagesBuilds runs Images on a tree whose four records name HEAD
// and reads which images it builds again.
func TestImagesBuilds(t *testing.T) {
	names := []string{"dra-voip-node", "voip-controller", "voip-relay", "rtpengine"}
	for _, tc := range []struct {
		name   string
		commit string            // of the records, if not HEAD
		prefix string            // before the records' image IDs
		noID   string            // the name whose record has no image ID
		ids    map[string]string // the runtime's image IDs that are not the records'
		want   string            // the names built, in order
	}{
		{name: "every image is its record's"},
		{name: "another image under a Go image's tag", ids: map[string]string{"voip-controller": "other"}, want: "voip-controller"},
		{name: "a Go image the runtime lacks", ids: map[string]string{"dra-voip-node": ""}, want: "dra-voip-node"},
		{name: "records of another commit", commit: "0a1b", want: "dra-voip-node voip-controller voip-relay"},
		{name: "IDs with docker's prefix", ids: map[string]string{"dra-voip-node": "sha256:id-dra-voip-node", "voip-controller": "sha256:id-voip-controller",
			"voip-relay": "sha256:id-voip-relay", "rtpengine": "sha256:id-rtpengine"}},
		{name: "records' IDs with docker's prefix", prefix: "sha256:"},
		{name: "another rtpengine", ids: map[string]string{"rtpengine": "other"}, want: "rtpengine"},
		{name: "no ID in the runtime or the record", noID: "voip-relay", ids: map[string]string{"voip-relay": ""}, want: "voip-relay"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, bin := t.TempDir(), t.TempDir()
			for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "t"}} {
				if _, err := Command(root, "git", args...); err != nil {
					t.Fatal(err)
				}
			}
			head, err := Command(root, "git", "rev-parse", "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			commit := cmp.Or(tc.commit, strings.TrimSpace(string(head)))
			files := map[string]string{filepath.Join(bin, "podman"): fakePodman, filepath.Join(root, "hack", "build-images.sh"): fakeBuild}
			for _, n := range names {
				image := "localhost/dra-voip/" + n + ":tag"
				if n == "rtpengine" {
					image = g0a.RTPengineImage
				}
				recID := tc.prefix + "id-" + n
				if n == tc.noID {
					recID = ""
				}
				files[filepath.Join(root, "_output", "images", n+".json")] = fmt.Sprintf(
					`{"image": %q, "imageID": %q, "upstream": {"commit": %q}}`, image, recID, commit)
				id, ok := tc.ids[n]
				if !ok {
					id = "id-" + n
				}
				files[filepath.Join(bin, "ids", n)] = id + "\n"
			}
			for f, s := range files {
				if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(f, []byte(s), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("CONTAINER_RUNTIME", "podman")
			t.Setenv("KIND_NODE_IMAGE_RECORD", filepath.Join(bin, "podman"))
			if recs := Images(t, root); len(recs) != len(names) {
				t.Errorf("Images() = %d records, want %d", len(recs), len(names))
			}
			built, _ := os.ReadFile(filepath.Join(root, "hack", "built"))
			if got := strings.Join(strings.Fields(string(built)), " "); got != tc.want {
				t.Errorf("Images() built %q, want %q", got, tc.want)
			}
		})
	}
}
