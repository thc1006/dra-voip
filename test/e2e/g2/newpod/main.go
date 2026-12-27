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

// Command newpod judges a run of test/e2e/g2/newpod.sh and prints what
// the new Kamailio Pod did to the calls in progress.
//
// Usage: newpod DIR
//
// It fails when Kamailio did not open within 5 minutes.
//
// A run without a failure is void when its Pod kept its dialogs or when
// evidence is missing.
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The Call-IDs that newpod.sh gives its two calls.
const (
	answered = "newpod-answered"
	ringing  = "newpod-ringing"
)

// openBound is the most Kamailio may take to open once the API server has
// its new Pod. newpod.sh waits longer.
const openBound = 5 * time.Minute

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: newpod DIR")
		os.Exit(2)
	}
	r := judge(os.Args[1])
	for _, l := range append(r.report, r.voids...) {
		fmt.Println(l)
	}
	fmt.Println("newpod: " + r.result())
	if r.result() != "PASS" {
		os.Exit(1)
	}
}

// run is a run of newpod.sh: its directory, the marks of its times.txt,
// what to print of it, why it fails and what could not be judged.
type run struct {
	dir                  string
	at                   map[string]time.Time
	report, fails, voids []string
}

func (r *run) say(format string, a ...any) { r.report = append(r.report, fmt.Sprintf(format, a...)) }

func (r *run) fail(format string, a ...any) { r.fails = append(r.fails, fmt.Sprintf(format, a...)) }

func (r *run) void(format string, a ...any) {
	if why := "void: " + fmt.Sprintf(format, a...); !slices.Contains(r.voids, why) {
		r.voids = append(r.voids, why)
	}
}

func (r *run) result() string {
	switch {
	case len(r.fails) > 0:
		return "FAIL\n" + strings.Join(r.fails, "\n")
	case len(r.voids) > 0:
		return "void"
	}
	return "PASS"
}

// judge judges the run in dir.
func judge(dir string) *run {
	r := &run{dir: dir}
	r.times()
	r.notes()
	r.dialogs()
	r.opened()
	return r
}

// times reads times.txt, whose last mark of each name counts.
func (r *run) times() {
	r.at = map[string]time.Time{}
	b, err := os.ReadFile(filepath.Join(r.dir, "times.txt"))
	if err != nil {
		r.void("%v", err)
	}
	for l := range strings.Lines(string(b)) {
		name, ns, _ := strings.Cut(l, " ")
		n, err := strconv.ParseInt(strings.TrimSuffix(ns, "\n"), 10, 64)
		if err != nil || !strings.HasSuffix(ns, "\n") {
			r.void("times.txt has a line %q", l)
			continue
		}
		r.at[name] = time.Unix(0, n).UTC()
	}
}

// notes says what was replaced, and what newpod.sh noted of the run.
func (r *run) notes() {
	pods, err := os.ReadFile(filepath.Join(r.dir, "pods.txt"))
	if err != nil || !strings.HasSuffix(string(pods), "\n") {
		r.void("pods.txt does not name the Pods: %v", err)
	}
	notes, err := os.ReadFile(filepath.Join(r.dir, "notes.txt"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		r.void("%v", err)
	}
	for l := range strings.Lines(string(pods) + string(notes)) {
		r.say("%s", strings.TrimSpace(l))
	}
}

// has reports whether times.txt has every mark, and voids r if not.
func (r *run) has(marks ...string) bool {
	ok := true
	for _, m := range marks {
		if r.at[m].IsZero() {
			r.void("times.txt has no %s", m)
			ok = false
		}
	}
	return ok
}

// dialogs voids a run that did not have the answered call's dialog, or
// whose new Pod kept it. Kamailio writes a dialog to its database once the
// call is answered.
func (r *run) dialogs() {
	for _, c := range [][2]string{{"dialogs-before.txt", answered}, {"dialogs-after.txt", ""}} {
		b, err := os.ReadFile(filepath.Join(r.dir, c[0]))
		if err != nil {
			r.void("%v", err)
			continue
		}
		ids := slices.DeleteFunc(strings.Fields(string(b)), func(id string) bool { return id != answered && id != ringing })
		if got := strings.Join(ids, " "); got != c[1] {
			r.void("%s: dialogs %q of the two calls, want %q", c[0], got, c[1])
		}
	}
}

// opened judges when the ControlTerm said Open. closed is when newpod.sh
// began its last look that did not find that.
func (r *run) opened() {
	if !r.at["replaced"].IsZero() && r.at["closed"].Sub(r.at["replaced"]) > openBound {
		r.fail("the ControlTerm did not say Open within %v of the new Pod", openBound)
		return
	}
	if r.has("gone", "closed", "open") {
		r.say("the ControlTerm said Open %v after the old Pod was gone", r.at["open"].Sub(r.at["gone"]).Round(time.Millisecond))
	}
}
