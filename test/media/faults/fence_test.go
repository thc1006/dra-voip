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

package faults

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0b"
)

const (
	oldWorker = "dravoip-lab-worker-a"
	witness   = "dravoip-lab-cp"
)

// record is a virsh event record of every domain, in the format of
// libvirt v11.3.0's virsh event --all --loop --timestamp, with the
// witness's marks around lines, each "<seconds> <domain> <event>".
func record(lines ...string) string {
	at := func(s string) string { return "2026-12-14 09:00:" + s + "+0000: event " }
	mark := func(s, uri string) string {
		return at(s) + "'metadata-change' for domain '" + witness + "': type element, uri " + uri + "\n"
	}
	b := mark("00.100", g0b.MonitorURI)
	for _, l := range lines {
		f := strings.SplitN(l, " ", 3)
		b += at(f[0]) + "'lifecycle' for domain '" + f[1] + "': " + f[2] + "\n"
	}
	b += mark("59.000", g0b.MonitorURI+"/end")
	return b + "event loop interrupted\nevents received: " + strconv.Itoa(len(lines)+2) + "\n\n"
}

func TestCheckFence(t *testing.T) {
	f := Fence{Domain: oldWorker, Start: time.Date(2026, 12, 14, 9, 0, 10, 0, time.UTC), End: time.Date(2026, 12, 14, 9, 0, 11, 0, time.UTC)}
	for _, tc := range []struct {
		name, record, why string
	}{
		{"fenced", record("01.000 dravoip-lab-ua-1 Started Booted", "10.400 "+oldWorker+" Stopped Destroyed", "30.000 dravoip-lab-ua-1 Stopped Destroyed"), ""},
		{"started again", record("10.400 "+oldWorker+" Stopped Destroyed", "30.000 "+oldWorker+" Started Booted"), "after it was fenced"},
		{"resumed", record("10.400 "+oldWorker+" Stopped Destroyed", "30.000 "+oldWorker+" Resumed Snapshot"), "after it was fenced"},
		{"stopped again", record("10.400 "+oldWorker+" Stopped Destroyed", "30.000 "+oldWorker+" Stopped Destroyed"), "after it was fenced"},
		{"stopped early", record("09.000 " + oldWorker + " Stopped Destroyed"), "before the destroy"},
		{"shut down", record("10.400 " + oldWorker + " Stopped Shutdown"), "no Stopped Destroyed"},
		{"another domain", record("10.400 dravoip-lab-worker-b Stopped Destroyed"), "no Stopped Destroyed"},
		{"no end mark", strings.Replace(record("10.400 "+oldWorker+" Stopped Destroyed"), "/end", "", 1), "end mark"},
	} {
		l, err := g0b.ParseDomainEvents(strings.NewReader(tc.record), "", g0b.MonitorURI)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		at, err := CheckFence(l, f)
		switch {
		case tc.why == "" && (err != nil || !at.Equal(time.Date(2026, 12, 14, 9, 0, 10, 400e6, time.UTC))):
			t.Errorf("%s: CheckFence = %v, %v; want the stop at 10.400", tc.name, at, err)
		case tc.why != "" && (err == nil || !strings.Contains(err.Error(), tc.why)):
			t.Errorf("%s: CheckFence error %v, want %q", tc.name, err, tc.why)
		}
	}
}
