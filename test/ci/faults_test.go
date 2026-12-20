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
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// faultBuild is a go build or go install in a script that sets the
// dravoip_faults tag: the package it builds, or why none can be read.
type faultBuild struct {
	line            int
	pkg, unreadable string
}

var (
	goBuild    = regexp.MustCompile(`(^|[\s;&|(])go\s+(build|install)\s`)
	tagsValue  = regexp.MustCompile(`\s-tags[= ]\s*("[^"]*"|'[^']*'|\S+)`)
	faultsTag  = regexp.MustCompile(`(^|,)dravoip_faults(,|$)`)
	modulePath = "github.com/thc1006/dra-voip/"
)

// faultBuilds returns the builds with the dravoip_faults tag in the shell
// text b. Lines ending in a backslash are joined first.
func faultBuilds(b string) []faultBuild {
	var builds []faultBuild
	lines := strings.Split(b, "\n")
	for i := 0; i < len(lines); i++ {
		n, line := i+1, lines[i]
		for strings.HasSuffix(line, "\\") && i+1 < len(lines) {
			i++
			line = strings.TrimSuffix(line, "\\") + " " + lines[i]
		}
		if c := strings.Index(line, " #"); c >= 0 {
			line = line[:c]
		}
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") || !goBuild.MatchString(line) {
			continue
		}
		m := tagsValue.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		tags := strings.Trim(m[1], `"'`)
		if strings.Contains(tags, "$") {
			builds = append(builds, faultBuild{line: n, unreadable: "its -tags " + m[1] + " cannot be read"})
			continue
		}
		if !faultsTag.MatchString(tags) {
			continue
		}
		fb := faultBuild{line: n, unreadable: "no package can be read"}
		words := strings.Fields(line)
		for _, w := range slices.Backward(words) {
			w = strings.TrimRight(strings.Trim(w, `"'`), ");")
			if strings.HasPrefix(w, "./") || strings.HasPrefix(w, modulePath) {
				fb.pkg, fb.unreadable = "./"+strings.TrimPrefix(strings.TrimPrefix(w, "./"), modulePath), ""
				break
			}
		}
		builds = append(builds, fb)
	}
	return builds
}

// make test runs with -tags dravoip_faults the tests of every package that
// a script under hack or test builds with that tag.
func TestFaultBuildsTested(t *testing.T) {
	b, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^\t.* test -race -tags dravoip_faults (.+)$`).FindSubmatch(b)
	if m == nil {
		t.Fatal("make test has no run with -tags dravoip_faults")
	}
	tested := strings.Fields(string(m[1]))
	covered := func(pkg string) bool {
		for _, p := range tested {
			if p == pkg || strings.HasSuffix(p, "/...") && strings.HasPrefix(pkg+"/", strings.TrimSuffix(p, "...")) {
				return true
			}
		}
		return false
	}
	found := 0
	for _, dir := range []string{"../../hack", "../../test"} {
		err := filepath.WalkDir(dir, func(f string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(f, ".sh") || strings.HasSuffix(f, "_test.sh") {
				return err
			}
			b, err := os.ReadFile(f)
			if err != nil {
				return err
			}
			for _, fb := range faultBuilds(string(b)) {
				found++
				switch {
				case fb.unreadable != "":
					t.Errorf("%s:%d: a go build that make test may have to cover, but %s", f, fb.line, fb.unreadable)
				case !covered(fb.pkg):
					t.Errorf("%s:%d builds %s with -tags dravoip_faults, but make test does not test it with that tag", f, fb.line, fb.pkg)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if found == 0 {
		t.Error("no script builds with -tags dravoip_faults: the check found nothing to check")
	}
}

func TestFaultBuildLines(t *testing.T) {
	for _, tc := range []struct{ line, pkg, unreadable string }{
		{line: "CGO_ENABLED=0 go build -tags dravoip_faults -trimpath -o \"$F/x\" ./cmd/a", pkg: "./cmd/a"},
		{line: "go build -tags dravoip_faults \\\n  -o x ./cmd/a", pkg: "./cmd/a"},
		{line: "go build -tags=dravoip_faults ./cmd/a", pkg: "./cmd/a"},
		{line: "go build -tags e2e,dravoip_faults ./cmd/a", pkg: "./cmd/a"},
		{line: "go build -tags 'e2e,dravoip_faults' ./cmd/a", pkg: "./cmd/a"},
		{line: "go install -tags dravoip_faults ./cmd/a", pkg: "./cmd/a"},
		{line: "go build -tags dravoip_faults github.com/thc1006/dra-voip/cmd/a", pkg: "./cmd/a"},
		{line: "(cd \"$root\" && go build -tags dravoip_faults -o x ./cmd/a)", pkg: "./cmd/a"},
		{line: "go build -tags dravoip_faults ./cmd/a || exit 1", pkg: "./cmd/a"},
		{line: "go build -tags dravoip_faults ./cmd/a # the lab's", pkg: "./cmd/a"},
		{line: "go build -tags \"$TAGS\" ./cmd/a", unreadable: "its -tags \"$TAGS\" cannot be read"},
		{line: "go build -tags dravoip_faults \"$pkg\"", unreadable: "no package can be read"},
		{line: "go build -tags e2e ./cmd/a"},
		{line: "go build ./cmd/a"},
		{line: "# go build -tags dravoip_faults ./cmd/a"},
		{line: "echo go build -tags dravoip_faults_x ./cmd/a"},
	} {
		got := faultBuilds(tc.line)
		switch {
		case tc.pkg == "" && tc.unreadable == "":
			if len(got) != 0 {
				t.Errorf("%q: %+v, want no build", tc.line, got)
			}
		case len(got) != 1 || got[0].pkg != tc.pkg || got[0].unreadable != tc.unreadable:
			t.Errorf("%q: %+v, want package %q, unreadable %q", tc.line, got, tc.pkg, tc.unreadable)
		}
	}
}
