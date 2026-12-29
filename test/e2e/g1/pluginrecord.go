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
	"regexp"
	"strings"
	"time"
)

// PluginGap is a time in which kubelet had no connected dra.voip plugin. It
// ends with the journal unless one came back.
type PluginGap struct {
	From, To time.Time
	Back     bool
}

// PluginRecord is what a kubelet journal shows of the dra.voip plugin.
type PluginRecord struct {
	First, Last time.Time // of the journal's lines
	Gaps        []PluginGap
	Deleted     []time.Time // when kubelet deleted the driver's ResourceSlices
	Voids       []string    // how the journal is not whole
}

var kubeletPID = regexp.MustCompile(` kubelet\[(\d+)\]: `)

// ReadPlugin reads journal, in journalctl's short-iso-precise form, of a
// kubelet with verbosity 3 or more. As kubelet does, it takes a gap from the
// first of the lost connection and the unregistration to the next connection.
func ReadPlugin(journal string) PluginRecord {
	const driver = `driverName="dra.voip"`
	var r PluginRecord
	var gone time.Time
	pid := ""
	for l := range strings.Lines(journal) {
		_, at, _ := kubeletLines(l)
		if at.IsZero() {
			continue
		}
		if r.First.IsZero() {
			r.First = at
		}
		r.Last = at
		has := func(marks ...string) bool {
			calls, _, _ := kubeletLines(l, marks...)
			return len(calls) > 0
		}
		switch {
		case has(`"Connection changed"`, driver, "connected=true"):
			if !gone.IsZero() {
				r.Gaps = append(r.Gaps, PluginGap{From: gone, To: at, Back: true})
			}
			gone = time.Time{}
		case has(`"Connection changed"`, driver, "connected=false"), has(`"Unregistered DRA plugin"`, driver, "numPlugins=0"):
			if gone.IsZero() {
				gone = at
			}
		case has(`"Deleted ResourceSlices"`, driver):
			r.Deleted = append(r.Deleted, at)
		case has(" systemd-journald[", "Suppressed "):
			r.Voids = append(r.Voids, "journald dropped lines of kubelet by "+at.UTC().Format(time.TimeOnly))
		}
		if m := kubeletPID.FindStringSubmatch(l); m != nil {
			if pid != "" && m[1] != pid {
				r.Voids = append(r.Voids, fmt.Sprintf("kubelet's process %s was followed by %s at %s", pid, m[1], at.UTC().Format(time.TimeOnly)))
			}
			pid = m[1]
		}
	}
	if !gone.IsZero() {
		r.Gaps = append(r.Gaps, PluginGap{From: gone, To: r.Last})
	}
	if !strings.HasSuffix(journal, "\n") {
		r.Voids = append(r.Voids, "the journal is empty or its last line was cut")
	}
	return r
}
