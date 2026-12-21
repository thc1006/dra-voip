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

package ci

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// fakeGH writes a gh to dir/bin that logs its arguments to dir/gh.log,
// prints $DRAFT for release view and writes images.txt for release
// download, and a chart with version and appVersion 0.1.0.
func fakeGH(t *testing.T, dir string) string {
	t.Helper()
	bin := filepath.Join(dir, "bin")
	script := `#!/bin/sh
echo "$*" >>"` + filepath.Join(dir, "gh.log") + `"
case "$1 $2" in
"release view") echo "$DRAFT" ;;
"release download") echo "ghcr.io/o/r/dra-voip-node@sha256:1" >"$7/images.txt" ;;
esac
`
	chart := filepath.Join(dir, "deployments", "helm", "dra-voip", "Chart.yaml")
	if err := errors.Join(os.MkdirAll(bin, 0o755), os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755),
		os.MkdirAll(filepath.Dir(chart), 0o755), os.WriteFile(chart, []byte("version: 0.1.0\nappVersion: \"0.1.0\"\n"), 0o644)); err != nil {
		t.Fatal(err)
	}
	return bin
}

// A release candidate vX.Y.Z-rc.N releases a commit whose chart has
// appVersion X.Y.Z, into a draft that it marks as a pre-release.
func TestReleaseTag(t *testing.T) {
	run := step(t, load(t, "release.yml").Jobs["release"], "Check the tag and its release")
	for _, tc := range []struct {
		tag, draft string
		pass, edit bool
	}{
		{"v0.1.0", "true", true, false},
		{"v0.1.0-rc.0", "true", true, true},
		{"v0.1.1", "true", false, false},
		{"v0.1.1-rc.0", "true", false, false},
		{"v0.1.0-rc.0", "false", false, false},
		{"v0.1.0-rc.x", "true", false, false},
		{"v0.1.0-rc.", "true", false, false},
		{"v0.1.0-rc.1-x", "true", false, false},
		{"v0.1.0-rc.01", "true", false, false},
	} {
		dir := t.TempDir()
		bin := fakeGH(t, dir)
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", run)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "TAG="+tc.tag, "DRAFT="+tc.draft)
		out, err := cmd.CombinedOutput()
		log, _ := os.ReadFile(filepath.Join(dir, "gh.log"))
		var edits, want []string
		for line := range strings.Lines(string(log)) {
			if strings.HasPrefix(line, "release edit ") {
				edits = append(edits, line)
			}
		}
		if tc.edit {
			want = []string{"release edit " + tc.tag + " --draft=true --prerelease\n"}
		}
		if (err == nil) != tc.pass || !slices.Equal(edits, want) {
			t.Errorf("tag %s, draft %s: passed %v, gh %q; want passed %v and the edit %v: %s", tc.tag, tc.draft, err == nil, log, tc.pass, tc.edit, out)
		}
	}
}

// A chart tag chart/X.Y.Z-rc.N takes the images of the release vA-rc.N,
// A being the chart's appVersion.
func TestReleaseChartRelease(t *testing.T) {
	run := step(t, load(t, "release-chart.yml").Jobs["chart"], "Get the images of the appVersion's release")
	for tag, want := range map[string]string{"chart/0.1.0": "v0.1.0", "chart/0.1.0-rc.3": "v0.1.0-rc.3"} {
		dir := t.TempDir()
		bin := fakeGH(t, dir)
		output := filepath.Join(dir, "output")
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", run)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "TAG="+tag, "OUT="+filepath.Join(dir, "out"), "GITHUB_OUTPUT="+output)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("tag %s: %v: %s", tag, err, out)
		}
		got, _ := os.ReadFile(output)
		log, _ := os.ReadFile(filepath.Join(dir, "gh.log"))
		if string(got) != "release="+want+"\n" || !strings.Contains(string(log), "release download "+want+" ") {
			t.Errorf("tag %s: output %q, gh %q; want release=%s", tag, got, log, want)
		}
	}
	for _, tag := range []string{"chart/0.1.0-rc.x", "chart/0.1.0-rc.", "chart/0.1.0-rc.1-x", "chart/0.1.0-rc.01"} {
		dir := t.TempDir()
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", run)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "PATH="+fakeGH(t, dir)+":"+os.Getenv("PATH"), "TAG="+tag, "OUT="+filepath.Join(dir, "out"), "GITHUB_OUTPUT="+filepath.Join(dir, "output"))
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Errorf("tag %s: passed, want refused: %s", tag, out)
		}
		if _, err := os.Stat(filepath.Join(dir, "gh.log")); err == nil {
			t.Errorf("tag %s: gh ran, want the tag refused first", tag)
		}
	}
}

// ghFilter turns a GitHub Actions filter pattern into a regexp: * matches
// any characters but /, ** any characters, ? and + repeat the character or
// class before them, and [...] is a class.
func ghFilter(pattern string) *regexp.Regexp {
	var b strings.Builder
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; c {
		case '*':
			if strings.HasPrefix(pattern[i:], "**") {
				b.WriteString(".*")
				i++
			} else {
				b.WriteString("[^/]*")
			}
		case '?', '+':
			b.WriteByte(c)
		case '[':
			end := i + strings.IndexByte(pattern[i:], ']')
			b.WriteString(pattern[i : end+1])
			i = end
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return regexp.MustCompile("^" + b.String() + "$")
}

// The release workflows start only for release and release candidate tags.
func TestReleaseTagFilters(t *testing.T) {
	for name, tags := range map[string]map[string]bool{
		"release.yml": {"v0.1.0": true, "v0.1.0-rc.0": true, "v10.20.30-rc.12": true,
			"v0.1.0-rc.x": false, "v0.1.0-rc.1-x": false, "v0.1": false, "vX": false, "chart/0.1.0": false},
		"release-chart.yml": {"chart/0.1.0": true, "chart/0.1.0-rc.0": true,
			"chart/0.1.0-rc.x": false, "chart/0.1.0-rc.1-x": false, "chart/0.1": false, "chart/x/0.1.0": false, "v0.1.0": false},
	} {
		b, err := os.ReadFile("../../.github/workflows/" + name)
		if err != nil {
			t.Fatal(err)
		}
		var top struct {
			// YAML 1.1, which sigs.k8s.io/yaml reads, takes the key on for true.
			On struct {
				Push struct {
					Tags []string `json:"tags"`
				} `json:"push"`
			} `json:"true"`
		}
		if err := yaml.Unmarshal(b, &top); err != nil {
			t.Fatal(err)
		}
		for tag, want := range tags {
			got := slices.ContainsFunc(top.On.Push.Tags, func(p string) bool { return ghFilter(p).MatchString(tag) })
			if got != want {
				t.Errorf("%s: tag %s starts the workflow %v, want %v (filters %q)", name, tag, got, want, top.On.Push.Tags)
			}
		}
	}
}
