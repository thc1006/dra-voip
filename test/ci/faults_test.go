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
// dravoip_faults tag: the packages it builds, or why it cannot be read.
type faultBuild struct {
	line       int
	pkgs       []string
	unreadable string
}

const modulePath = "github.com/thc1006/dra-voip/"

// valueFlags are the flags of go build and go install that take the next
// word as their value when it is not joined with "=".
var valueFlags = map[string]bool{"-o": true, "-C": true, "-p": true, "-asmflags": true, "-buildmode": true,
	"-compiler": true, "-covermode": true, "-coverpkg": true, "-gccgoflags": true, "-gcflags": true, "-installsuffix": true, "-ldflags": true,
	"-mod": true, "-modfile": true, "-overlay": true, "-pgo": true, "-pkgdir": true, "-toolexec": true}

// shellWords splits a line as the shell would, without expansions: quotes
// are removed, and ;, &, |, ( and ) outside quotes are words of their own.
func shellWords(line string) []string {
	var words []string
	var w strings.Builder
	in, quote := false, rune(0)
	flush := func() {
		if in {
			words = append(words, w.String())
			w.Reset()
			in = false
		}
	}
	for _, r := range line {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			w.WriteRune(r)
		case r == '"' || r == '\'':
			quote, in = r, true
		case r == ' ' || r == '\t':
			flush()
		case strings.ContainsRune(";&|()", r):
			flush()
			words = append(words, string(r))
		default:
			w.WriteRune(r)
			in = true
		}
	}
	flush()
	return words
}

// tagsOf returns the value of the last -tags or --tags flag in words, and
// whether there was one.
func tagsOf(words []string) (string, bool) {
	tags, set := "", false
	for i := 0; i < len(words); i++ {
		switch w := words[i]; {
		case w == "-tags" || w == "--tags":
			if i+1 < len(words) {
				tags, set = words[i+1], true
				i++
			}
		case strings.HasPrefix(w, "-tags=") || strings.HasPrefix(w, "--tags="):
			_, tags, _ = strings.Cut(w, "=")
			set = true
		}
	}
	return tags, set
}

// faultBuilds returns the builds with the dravoip_faults tag in the shell
// text b, one per line. A line ending in a backslash is joined with the
// next, unless it is a comment. A command that names dravoip_faults with
// build or install and cannot be read makes its line unreadable, so the
// check fails closed.
func faultBuilds(b string) []faultBuild {
	var builds []faultBuild
	strip := regexp.MustCompile(`\s#.*$`)
	lines := strings.Split(b, "\n")
	for i := 0; i < len(lines); i++ {
		n, line := i+1, lines[i]
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		for strings.HasSuffix(line, "\\") && i+1 < len(lines) {
			i++
			line = strings.TrimSuffix(line, "\\") + " " + lines[i]
		}
		words := shellWords(strings.TrimSpace(strip.ReplaceAllString(line, "")))
		fb := faultBuild{line: n}
		// Each command of the line ends at a shell operator.
		start := 0
		for j := 0; j <= len(words); j++ {
			if j == len(words) || len(words[j]) == 1 && strings.Contains(";&|()", words[j]) {
				readCommand(&fb, words[:start], words[start:j])
				start = j + 1
			}
		}
		if len(fb.pkgs) > 0 || fb.unreadable != "" {
			builds = append(builds, fb)
		}
	}
	return builds
}

// readCommand adds the fault build of the command cmd to fb. before holds
// the words of the line ahead of cmd, where a GOFLAGS may be set.
func readCommand(fb *faultBuild, before, cmd []string) {
	text := strings.Join(cmd, " ")
	suspect := strings.Contains(text, "dravoip_faults") && regexp.MustCompile(`\b(build|install)\b`).MatchString(text)
	at := -1
	for j := 0; j+1 < len(cmd); j++ {
		if (cmd[j] == "go" || strings.HasPrefix(cmd[j], "$GO") || strings.HasPrefix(cmd[j], "${GO")) &&
			(cmd[j+1] == "build" || cmd[j+1] == "install") {
			at = j
			break
		}
	}
	if at < 0 {
		if suspect {
			fb.unreadable = "the check cannot read its command"
		}
		return
	}
	args := cmd[at+2:]
	// GOFLAGS on the line gives tags that the command's own -tags replaces.
	var goflags []string
	for _, w := range slices.Concat(before, cmd[:at]) {
		if v, ok := strings.CutPrefix(w, "GOFLAGS="); ok {
			goflags = append(goflags, strings.Fields(v)...)
		}
	}
	tags, set := tagsOf(args)
	if !set {
		tags, set = tagsOf(goflags)
	}
	if !set {
		if suspect {
			fb.unreadable = "the check cannot read its tags"
		}
		return
	}
	if strings.Contains(tags, "$") {
		fb.unreadable = "its tags " + tags + " cannot be read"
		return
	}
	// The last -tags wins, as in go's flag parsing.
	if !slices.Contains(strings.FieldsFunc(tags, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }), "dravoip_faults") {
		return
	}
	pkgs := 0
	for j := 0; j < len(args); j++ {
		w := args[j]
		switch {
		case valueFlags[w] || w == "-tags" || w == "--tags":
			j++
		case strings.HasPrefix(w, "-"):
		case strings.HasPrefix(w, "./") || strings.HasPrefix(w, modulePath):
			fb.pkgs = append(fb.pkgs, "./"+strings.TrimPrefix(strings.TrimPrefix(w, "./"), modulePath))
			pkgs++
		default:
			fb.unreadable = "no package can be read from " + w
		}
	}
	if pkgs == 0 && fb.unreadable == "" {
		fb.unreadable = "it names no package"
	}
}

// make test runs with -tags dravoip_faults the tests of every package that
// a script under hack or test builds with that tag. The *_test.sh scripts
// are left out on purpose: their go builds are fixtures of fake tools.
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
				if fb.unreadable != "" {
					t.Errorf("%s:%d: a go build that make test may have to cover, but %s", f, fb.line, fb.unreadable)
				}
				for _, pkg := range fb.pkgs {
					if !covered(pkg) {
						t.Errorf("%s:%d builds %s with -tags dravoip_faults, but make test does not test it with that tag", f, fb.line, pkg)
					}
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
	for _, tc := range []struct {
		text, pkgs, unreadable string
		line                   int
	}{
		{text: `CGO_ENABLED=0 go build -tags dravoip_faults -trimpath -o "$F/x" ./cmd/a`, pkgs: "./cmd/a"},
		{text: "go build -tags dravoip_faults \\\n  -o x ./cmd/a", pkgs: "./cmd/a"},
		{text: "go build -tags=dravoip_faults ./cmd/a", pkgs: "./cmd/a"},
		{text: "go build -tags e2e,dravoip_faults ./cmd/a", pkgs: "./cmd/a"},
		{text: "go build -tags 'e2e,dravoip_faults' ./cmd/a", pkgs: "./cmd/a"},
		{text: `go build -tags "e2e dravoip_faults" ./cmd/a`, pkgs: "./cmd/a"},
		{text: "go build --tags dravoip_faults ./cmd/a", pkgs: "./cmd/a"},
		{text: "go build --tags=dravoip_faults ./cmd/a", pkgs: "./cmd/a"},
		{text: "GOFLAGS=-tags=dravoip_faults go build ./cmd/a", pkgs: "./cmd/a"},
		{text: `GOFLAGS="-trimpath -tags=e2e,dravoip_faults" go install ./cmd/a`, pkgs: "./cmd/a"},
		{text: "GOFLAGS=-tags=dravoip_faults go build -tags e2e ./cmd/a"},
		{text: `"${GO:-go}" build -tags dravoip_faults ./cmd/a`, pkgs: "./cmd/a"},
		{text: "$GO install -tags dravoip_faults ./cmd/a", pkgs: "./cmd/a"},
		{text: "go build -tags e2e -tags dravoip_faults ./cmd/a", pkgs: "./cmd/a"},
		{text: "go build -tags dravoip_faults -tags e2e ./cmd/a"},
		{text: "go\tbuild\t-tags\tdravoip_faults\t./cmd/a", pkgs: "./cmd/a"},
		{text: "go build -tags dravoip_faults -o ./bin/x ./cmd/a", pkgs: "./cmd/a"},
		{text: "go build -tags dravoip_faults github.com/thc1006/dra-voip/cmd/a", pkgs: "./cmd/a"},
		{text: `(cd "$root" && go build -tags dravoip_faults -o x ./cmd/a)`, pkgs: "./cmd/a"},
		{text: "go build -tags dravoip_faults ./cmd/a || exit 1", pkgs: "./cmd/a"},
		{text: "go build -tags dravoip_faults ./cmd/a\t# the lab's", pkgs: "./cmd/a"},
		{text: "go build -tags dravoip_faults ./cmd/a # the lab's", pkgs: "./cmd/a"},
		{text: `go build -tags dravoip_faults -ldflags "-s -w" -covermode atomic -coverpkg ./cmd/b ./cmd/a`, pkgs: "./cmd/a"},
		{text: "go build -tags e2e ./cmd/a; go build -tags dravoip_faults ./cmd/b", pkgs: "./cmd/b"},
		{text: "go build -tags dravoip_faults ./cmd/a && go install -tags dravoip_faults ./cmd/b", pkgs: "./cmd/a ./cmd/b"},
		{text: "go build -tags dravoip_faults ./cmd/a && mk -t dravoip_faults build ./cmd/b", pkgs: "./cmd/a", unreadable: "the check cannot read its command"},
		{text: "go build -tags dravoip_faults ./cmd/a ./cmd/b", pkgs: "./cmd/a ./cmd/b"},
		{text: "# go build \\\ngo build -tags dravoip_faults ./cmd/a", pkgs: "./cmd/a", line: 2},
		{text: `go build -tags "$TAGS" ./cmd/a`, unreadable: "its tags $TAGS cannot be read"},
		{text: `go build -tags dravoip_faults "$pkg"`, unreadable: "no package can be read from $pkg"},
		{text: "xargs go build -tags dravoip_faults", unreadable: "it names no package"},
		{text: "mk -t dravoip_faults build ./cmd/a", unreadable: "the check cannot read its command"},
		{text: "go build -tags e2e ./cmd/a"},
		{text: "go build ./cmd/a"},
		{text: "# go build -tags dravoip_faults ./cmd/a"},
		{text: "echo go build -tags dravoip_faults_x ./cmd/a"},
		{text: `LABEL dra-voip.faults="dravoip_faults"`},
	} {
		got := faultBuilds(tc.text)
		switch {
		case tc.pkgs == "" && tc.unreadable == "":
			if len(got) != 0 {
				t.Errorf("%q: %+v, want no build", tc.text, got)
			}
		case len(got) != 1 || strings.Join(got[0].pkgs, " ") != tc.pkgs || got[0].unreadable != tc.unreadable:
			t.Errorf("%q: %+v, want packages %q, unreadable %q", tc.text, got, tc.pkgs, tc.unreadable)
		case tc.line != 0 && got[0].line != tc.line:
			t.Errorf("%q: line %d, want %d", tc.text, got[0].line, tc.line)
		}
	}
}
