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

package gatefault

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
)

func TestImage(t *testing.T) {
	const commit, digest = "eafcf2f30c1d", "sha256:4c2c"
	build := func(tags, rev, modified string) *debug.BuildInfo {
		return &debug.BuildInfo{GoVersion: "go1.26.12", Path: "github.com/thc1006/dra-voip/cmd/voip-relay",
			Main:     debug.Module{Path: "github.com/thc1006/dra-voip", Version: "(devel)"},
			Settings: []debug.BuildSetting{{Key: "-tags", Value: tags}, {Key: "vcs.revision", Value: rev}, {Key: "vcs.modified", Value: modified}}}
	}
	good := build("dravoip_faults", commit, "false")
	for _, tc := range []struct {
		name      string
		bi        *debug.BuildInfo
		sbom, ran string
		void      string
	}{
		{"faults build", good, versionM(good), "localhost/dra-voip/voip-relay-faults@" + digest, ""},
		{"no tag", build("", commit, "false"), versionM(build("", commit, "false")), digest, "without dravoip_faults"},
		{"other commit", build("dravoip_faults", "b55864b06", "false"), versionM(build("dravoip_faults", "b55864b06", "false")), digest, "not " + commit},
		{"modified", build("dravoip_faults", commit, "true"), versionM(build("dravoip_faults", commit, "true")), digest, `vcs.modified "true"`},
		{"other image", good, versionM(good), "localhost/dra-voip/voip-relay@sha256:9999", "not the faults image"},
		{"other sbom", good, versionM(build("", commit, "false")), digest, "sbom.txt"},
	} {
		o := imageChecked(tc.bi, []byte(tc.sbom), digest, tc.ran, commit)
		if tc.void == "" {
			if o.Kind != "gatefault-image" || o.Result != "holds" {
				t.Errorf("%s: %+v, want it to hold", tc.name, o)
			}
			continue
		}
		if o.Result != "void" || len(o.Reasons) != 1 || !strings.Contains(string(o.Reasons[0]), tc.void) {
			t.Errorf("%s: %+v, want one void with %q", tc.name, o, tc.void)
		}
	}
}

// versionM writes what go version -m prints.
func TestVersionM(t *testing.T) {
	go1, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go command")
	}
	bin := filepath.Join(t.TempDir(), "voip-relay")
	b, err := os.ReadFile(os.Args[0])
	if err == nil {
		err = os.WriteFile(bin, b, 0o700)
	}
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(go1, "version", "-m", "voip-relay")
	cmd.Dir = filepath.Dir(bin)
	want, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("no build info")
	}
	if got := versionM(bi); got != string(want) {
		t.Errorf("versionM =\n%s\nwant\n%s", got, want)
	}
}

// No release image may be a faults build.
func TestReleaseContainerfiles(t *testing.T) {
	files, err := filepath.Glob("../../../../images/*/Containerfile")
	if err != nil || len(files) == 0 {
		t.Fatalf("Containerfiles %q, %v", files, err)
	}
	files = append(files, "../../../../cmd/Containerfile")
	slices.Sort(files)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "dravoip_faults") {
			t.Errorf("%s names dravoip_faults", f)
		}
	}
}
