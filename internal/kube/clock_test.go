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

package kube

import (
	"testing"
	"time"
)

func TestClockOffset(t *testing.T) {
	const date = "Wed, 23 Dec 2026 12:00:00 GMT"
	at := func(s string) time.Time {
		tm, err := time.Parse(time.TimeOnly, s)
		if err != nil {
			t.Fatal(err)
		}
		return time.Date(2026, 12, 23, tm.Hour(), tm.Minute(), tm.Second(), tm.Nanosecond(), time.UTC)
	}
	for _, c := range []struct {
		name, date, sent, received string
		want                       time.Duration
	}{
		{"in step", date, "12:00:00.2", "12:00:00.4", 0},
		{"ahead", date, "12:00:10.2", "12:00:10.4", 10 * time.Second},
		{"behind", date, "11:59:57.1", "11:59:57.3", -3 * time.Second},
		// The Date's second is half over on average.
		{"late in the Date's second", date, "12:00:00.9", "12:00:00.9", 0},
		// Not the time it was sent or received.
		{"slow answer", "Wed, 23 Dec 2026 12:00:02 GMT", "12:00:00.1", "12:00:06.1", time.Second},
	} {
		got, err := ClockOffset(c.date, at(c.sent), at(c.received))
		if err != nil || got != c.want {
			t.Errorf("%s: got %v, %v; want %v", c.name, got, err, c.want)
		}
	}
	for _, d := range []string{"", "2026-12-23T12:00:00Z"} {
		if got, err := ClockOffset(d, at("12:00:00"), at("12:00:00")); err == nil {
			t.Errorf("Date %q: got %v, want an error", d, got)
		}
	}
}
