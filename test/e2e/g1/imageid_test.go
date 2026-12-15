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

package g1

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// fakeLoad is a cluster.sh load that adds its arguments to the file
// loaded and prints IMAGE@digest for each image.
const fakeLoad = `#!/bin/sh
echo "$@" >>"$(dirname "$0")/loaded"
shift 2
for i; do echo "$i@digest"; done
`

// fakeRebuild is a build-images.sh that lists the names it is given and
// writes an empty record of each.
const fakeRebuild = `#!/bin/sh
echo "$1" >>"$(dirname "$0")/built"
echo '{}' >"$(dirname "$0")/../_output/images/$1.json"
`

// writeFiles writes the files, by path, as executables.
func writeFiles(t *testing.T, files map[string]string) {
	t.Helper()
	for f, s := range files {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLoadImages(t *testing.T) {
	recs := []ImageRecord{{Image: "localhost/dra-voip/dra-voip-node:t", ImageID: "id-node"}, {Image: "localhost/dra-voip/voip-relay:t", ImageID: "id-relay"}}
	digests := "localhost/dra-voip/dra-voip-node:t@digest localhost/dra-voip/voip-relay:t@digest"
	for _, tc := range []struct {
		name string
		ids  map[string]string // the runtime's image IDs, by name
		want string            // the digests
		err  string            // in the error
	}{
		{name: "every image is its record's", ids: map[string]string{"dra-voip-node": "id-node", "voip-relay": "id-relay"}, want: digests},
		{name: "IDs with docker's prefix", ids: map[string]string{"dra-voip-node": "sha256:id-node", "voip-relay": "sha256:id-relay"}, want: digests},
		{name: "another voip-relay under its tag", ids: map[string]string{"dra-voip-node": "id-node", "voip-relay": "other"},
			err: `localhost/dra-voip/voip-relay:t is image "other", not its record's "id-relay"`},
		{name: "no voip-relay in the runtime", ids: map[string]string{"dra-voip-node": "id-node"}, err: "voip-relay:t: exit status 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, bin := t.TempDir(), t.TempDir()
			files := map[string]string{filepath.Join(bin, "podman"): fakePodman, filepath.Join(root, "hack", "kind", "cluster.sh"): fakeLoad}
			for n, id := range tc.ids {
				files[filepath.Join(bin, "ids", n)] = id + "\n"
			}
			writeFiles(t, files)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			d, err := loadImages(root, "podman", recs)
			if got := strings.Join(d, " "); got != tc.want || !strings.Contains(fmt.Sprint(err), tc.err) {
				t.Errorf("loadImages() = %q, %v, want %q, an error with %q", got, err, tc.want, tc.err)
			}
		})
	}
}

// TestImagesRuntime runs images with a runtime that fails for an image it
// lacks, as podman and docker do, and reads which images it builds again.
func TestImagesRuntime(t *testing.T) {
	kindFlag(t)
	for _, tc := range []struct {
		name  string
		ids   map[string]string // the runtime's image IDs that are not the records'; "" for no image
		norec string            // the image without a record
		want  string            // the names built
	}{
		{name: "another voip-relay", ids: map[string]string{"voip-relay": "other"}, want: "voip-relay"},
		{name: "no voip-relay in the runtime", ids: map[string]string{"voip-relay": ""}, want: "voip-relay"},
		{name: "no rtpengine and no record of it", ids: map[string]string{"rtpengine": ""}, norec: "rtpengine", want: "rtpengine"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, bin := t.TempDir(), t.TempDir()
			for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "t"}} {
				if _, err := kind.Command(root, "git", args...); err != nil {
					t.Fatal(err)
				}
			}
			head, err := kind.Command(root, "git", "rev-parse", "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			files := map[string]string{filepath.Join(bin, "podman"): fakePodman, filepath.Join(root, "hack", "build-images.sh"): fakeRebuild}
			for _, n := range []string{"dra-voip-node", "voip-controller", "voip-relay", "rtpengine"} {
				image := "localhost/dra-voip/" + n + ":tag"
				if n == "rtpengine" {
					image = g0a.RTPengineImage
				}
				if n != tc.norec {
					files[filepath.Join(root, "_output", "images", n+".json")] = fmt.Sprintf(
						`{"image": %q, "imageID": "id-%s", "upstream": {"commit": %q}}`, image, n, strings.TrimSpace(string(head)))
				}
				id, ok := tc.ids[n]
				if !ok {
					id = "id-" + n
				}
				if id != "" {
					files[filepath.Join(bin, "ids", n)] = id + "\n"
				}
			}
			writeFiles(t, files)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("CONTAINER_RUNTIME", "podman")
			t.Setenv("KIND_NODE_IMAGE_RECORD", filepath.Join(bin, "podman"))
			images(t, root)
			built, _ := os.ReadFile(filepath.Join(root, "hack", "built"))
			if got := strings.Join(strings.Fields(string(built)), " "); got != tc.want {
				t.Errorf("images() built %q, want %q", got, tc.want)
			}
		})
	}
}
