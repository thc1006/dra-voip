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
// It fails when Kamailio did not open within 5 minutes, or when no new
// call was answered within a minute of the ControlTerm's Open, or one was
// before.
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

	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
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
	r.newCalls()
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

// sipLog returns the lines of the sip.log of ua in dir that can be read,
// and whether these are all.
func (r *run) sipLog(dir, ua string) ([]sip.SIPLine, bool) {
	path := filepath.Join(dir, ua, "out/sip.log")
	lines, err := sip.ReadSIPLog(filepath.Join(r.dir, path))
	if err == nil && len(lines) == 0 {
		err = fmt.Errorf("%s is empty", path)
	}
	if err != nil {
		r.void("%v", err)
	}
	return lines, err == nil
}

// find returns the first of lines that a UA sent or got with status, 0 for
// a request, of method.
func find(lines []sip.SIPLine, sent bool, status int, method string) (sip.SIPLine, bool) {
	i := slices.IndexFunc(lines, func(l sip.SIPLine) bool { return l.Sent == sent && l.Status == status && l.Method == method })
	if i < 0 {
		return sip.SIPLine{}, false
	}
	return lines[i], true
}

// newCalls judges when the first new call after the old Pod was answered.
func (r *run) newCalls() {
	logs, err := filepath.Glob(filepath.Join(r.dir, "new-*"))
	if err != nil {
		r.void("%v", err)
	}
	var first, last time.Time // the first answer, the last INVITE
	whole := true
	for _, log := range logs {
		lines, ok := r.sipLog(filepath.Base(log), "ua-e")
		whole = whole && ok
		if l, ok := find(lines, true, 0, "INVITE"); ok && l.At.After(last) {
			last = l.At
		}
		if l, ok := find(lines, false, 200, "INVITE"); ok && l.At.After(r.at["gone"]) && (first.IsZero() || l.At.Before(first)) {
			first = l.At
		}
	}
	if !r.has("gone", "closed") {
		return
	}
	// The executor opens Kamailio just before the ControlTerm says so.
	if !first.IsZero() && first.Before(r.at["closed"].Add(-time.Second)) {
		r.fail("a new call was answered before Open")
	}
	if !r.has("open") {
		return
	}
	bound := r.at["open"].Add(time.Minute)
	switch late := first.IsZero() || first.After(bound); {
	case late && (!whole || first.IsZero() && last.Before(bound)):
		r.void("no answer to a new call within a minute of Open, but not every try is known")
	case late:
		r.fail("no new call was answered within a minute of Open")
	}
	if !first.IsZero() {
		r.say("first new call answered %v after the old Pod was gone, of %d calls tried", first.Sub(r.at["gone"]).Round(time.Millisecond), len(logs))
	}
}
