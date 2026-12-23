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
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/rest"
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

func TestClockWatch(t *testing.T) {
	var behind atomic.Int64 // how far the server's Date is behind, in seconds
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Date", time.Now().Add(-time.Duration(behind.Load())*time.Second).UTC().Format(http.TimeFormat))
	}))
	defer srv.Close()
	c, warnings := newTestClock()
	var offset float64
	c.Set = func(s float64) { offset = s }
	cfg := &rest.Config{Host: srv.URL}
	c.Watch(cfg)
	hc, err := rest.HTTPClientFor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []int64{10, 0, -10} {
		behind.Store(b)
		resp, err := hc.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		// Off by at most a second while the round trip takes less.
		if math.Abs(offset-float64(b)) > 1 {
			t.Errorf("Date %d s behind: offset %v s", b, offset)
		}
		// Within the first warning's minute.
		if n := warnings(); n != 1 {
			t.Errorf("Date %d s behind: %d warnings, want 1", b, n)
		}
	}
}

func TestClockWatchLasting(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Date", time.Now().Add(-1500*time.Millisecond).UTC().Format(http.TimeFormat))
	}))
	defer srv.Close()
	c, warnings := newTestClock()
	cfg := &rest.Config{Host: srv.URL}
	c.Watch(cfg)
	hc, err := rest.HTTPClientFor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for start := time.Now(); time.Since(start) < 3*time.Second; n++ {
		resp, err := hc.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	if w := warnings(); w != 1 {
		t.Errorf("%d responses in 3 s from a server 1.5 s behind: %d warnings, want 1", n, w)
	}
}

// newTestClock returns a Clock with a margin of 1 s and a count of its warnings.
func newTestClock() (*Clock, func() int) {
	var log strings.Builder
	c := &Clock{Margin: time.Second, Set: func(float64) {}, Log: slog.New(slog.NewTextHandler(&log, nil))}
	return c, func() int { return strings.Count(log.String(), "level=WARN") }
}

// Ahead, the first whole second already warns.
func TestClockMargins(t *testing.T) {
	for off, want := range map[time.Duration]int{
		-10 * time.Second: 1, -2 * time.Second: 1, -time.Second: 0, 0: 0, time.Second: 1, 10 * time.Second: 1,
	} {
		c, warnings := newTestClock()
		c.observe(off, time.Now())
		if n := warnings(); n != want {
			t.Errorf("offset %v: %d warnings, want %d", off, n, want)
		}
	}
}

// A lasting offset between two whole seconds gives estimates of both,
// and still one warning a minute.
func TestClockLastingOffset(t *testing.T) {
	start := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	for _, off := range []time.Duration{300 * time.Millisecond, 1400 * time.Millisecond, 1500 * time.Millisecond, -1400 * time.Millisecond} {
		c, warnings := newTestClock()
		seen := map[time.Duration]bool{}
		for i := range 1000 {
			now := start.Add(time.Duration(i) * 10 * time.Millisecond)
			est, err := ClockOffset(now.Add(-off).Format(http.TimeFormat), now, now)
			if err != nil {
				t.Fatal(err)
			}
			seen[est] = true
			c.observe(est, now)
		}
		if n := warnings(); len(seen) != 2 || n != 1 {
			t.Errorf("offset %v over 10 s: estimates %v, %d warnings; want two estimates and one warning", off, seen, n)
		}
	}
}

func TestClockWarnsAgain(t *testing.T) {
	start := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	c, warnings := newTestClock()
	for _, s := range []struct {
		at, off  time.Duration
		warnings int
	}{
		{0, 0, 0},
		{time.Second, 2 * time.Second, 1},
		{2 * time.Minute, 0, 1},
		{3 * time.Minute, 2 * time.Second, 2},
		{3*time.Minute + 30*time.Second, 2 * time.Second, 2},
		// Still beyond a minute later.
		{4*time.Minute + time.Second, 2 * time.Second, 3},
		{4*time.Minute + 10*time.Second, 0, 3},
		{4*time.Minute + 20*time.Second, -3 * time.Second, 3},
	} {
		c.observe(s.off, start.Add(s.at))
		if n := warnings(); n != s.warnings {
			t.Errorf("offset %v at %v: %d warnings, want %d", s.off, s.at, n, s.warnings)
		}
	}
}
