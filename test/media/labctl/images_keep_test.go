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
	"os"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// A new archive written over the old one, as scp does, leaves the
// build's copy as it was loaded.
func TestBuildKeepsArchives(t *testing.T) {
	l, err := imagesHost(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imagesDir(l.e.StateDir), "rtpengine.tar"), []byte("newer"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"rtpengine.tar", "pjsua.tar"} {
		p := filepath.Join(l.e.StateDir, "builds", testBuild, "images", a)
		if b, err := os.ReadFile(p); err != nil || string(b) != "archive "+a {
			t.Errorf("%s = %q, %v; want %q", p, b, err, "archive "+a)
		}
	}
}

func TestDownLeavesArchives(t *testing.T) {
	h := cleanHost(t)
	e := h.env()
	a, err := NewAttempt(e.StateDir, testBuild, prereqRaw())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Intent(Resource{Kind: KindDir, Name: lab.ImageDir}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(e.StateDir, "builds", testBuild, "images", "pjsua.tar")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Down(t.Context(), e, DownOptions{}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "archive" {
		t.Errorf("after down %s = %q, %v; want %q", p, b, err, "archive")
	}
}
