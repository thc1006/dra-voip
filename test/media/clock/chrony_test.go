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

package clock_test

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/clock"
)

const unsynced = "Not synchronised" //nolint:misspell // chronyc's spelling

const tracking = "0A4E0001,10.78.0.1,11,1796400000.000000000,-0.000040000,0.000050000,0.000045000,6.500,0.100,1.500,0.000300000,0.000090000,64.0,Normal"

func TestParseTracking(t *testing.T) {
	got, err := clock.ParseTracking(tracking + "\n")
	if err != nil {
		t.Fatal(err)
	}
	want := clock.Tracking{
		RefID: "0A4E0001", Name: "10.78.0.1", Stratum: 11, RefTime: 1796400000,
		SystemTime: -0.00004, LastOffset: 0.00005, RMSOffset: 0.000045,
		Frequency: 6.5, ResidualFreq: 0.1, Skew: 1.5,
		RootDelay: 0.0003, RootDispersion: 0.00009, UpdateInterval: 64,
		Leap: "Normal", Line: tracking,
	}
	if got != want {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	for _, bad := range []string{
		tracking[:strings.LastIndex(tracking, ",")],
		tracking + ",Normal",
		strings.Replace(tracking, "1.500", "1.5x", 1),
		strings.Replace(tracking, ",11,", ",eleven,", 1),
		strings.Replace(tracking, "0A4E0001", "10.78.0.1", 1),
		strings.Replace(tracking, "0A4E0001", "0A4E01", 1),
		strings.Replace(tracking, "-0.000040000", "-inf", 1),
		strings.Replace(tracking, "1.500", "nan", 1),
		strings.Replace(tracking, "1.500", "-0.500", 1),
		"",
	} {
		if got, err := clock.ParseTracking(bad); err == nil {
			t.Errorf("ParseTracking(%q) = %+v, want an error", bad, got)
		}
	}
}

func TestConverged(t *testing.T) {
	base, err := clock.ParseTracking(tracking)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		edit func(*clock.Tracking)
		why  string
	}{
		{"synced", func(*clock.Tracking) {}, ""},
		{"skew at limit", func(tr *clock.Tracking) { tr.Skew = 2.0 }, ""},
		{"skew over", func(tr *clock.Tracking) { tr.Skew = 2.01 }, "skew 2.01 ppm > 2"},
		{"first boot", func(tr *clock.Tracking) { tr.Skew = 1000000 }, "skew 1e+06 ppm > 2"},
		{"slow at limit", func(tr *clock.Tracking) { tr.SystemTime = 0.001 }, ""},
		{"fast at limit", func(tr *clock.Tracking) { tr.SystemTime = -0.001 }, ""},
		{"fast over", func(tr *clock.Tracking) { tr.SystemTime = -0.0011 }, "system time -0.0011 s, beyond 0.001"},
		{"slow over", func(tr *clock.Tracking) { tr.SystemTime = 0.0011 }, "system time 0.0011 s, beyond 0.001"},
		{"skew NaN", func(tr *clock.Tracking) { tr.Skew = math.NaN() }, "skew NaN ppm > 2"},
		{"system time NaN", func(tr *clock.Tracking) { tr.SystemTime = math.NaN() }, "system time NaN s, beyond 0.001"},
		{"local reference", func(tr *clock.Tracking) { tr.RefID = "7F7F0101" }, "reference ID 7F7F0101, want 0A4E0001"},
		{"unsynced", func(tr *clock.Tracking) { tr.Leap = unsynced }, "leap status " + unsynced + ", want Normal"},
		{"reference ID first", func(tr *clock.Tracking) { tr.RefID, tr.Leap = "7F7F0101", unsynced }, "reference ID 7F7F0101, want 0A4E0001"},
		{"leap before skew", func(tr *clock.Tracking) { tr.Leap, tr.Skew = unsynced, 3 }, "leap status " + unsynced + ", want Normal"},
		{"skew before system time", func(tr *clock.Tracking) { tr.Skew, tr.SystemTime = 3, 0.002 }, "skew 3 ppm > 2"},
	} {
		tr := base
		c.edit(&tr)
		ok, why := clock.Converged(tr, clock.DefaultConvergeParams())
		if ok != (c.why == "") || why != c.why {
			t.Errorf("%s: got %v, %q, want %q", c.name, ok, why, c.why)
		}
	}
}

// fakeClock moves only when slept on or when a read takes time.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func (c *fakeClock) sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.t = c.t.Add(max(d, 0))
	return nil
}

// reader's read n (from 1) takes took and converges from read good on, or
// fails while n <= fail.
func (c *fakeClock) reader(t *testing.T, good, fail int, took time.Duration) func(context.Context) (clock.Tracking, error) {
	n := 0
	return func(context.Context) (clock.Tracking, error) {
		n++
		c.t = c.t.Add(took)
		if n <= fail {
			return clock.Tracking{}, errors.New("506 Cannot talk to daemon")
		}
		tr, err := clock.ParseTracking(tracking)
		if err != nil {
			t.Fatal(err)
		}
		if n < good {
			tr.Skew = 3
		}
		return tr, nil
	}
}

func TestWaitConverged(t *testing.T) {
	p := clock.DefaultConvergeParams()
	for _, c := range []struct {
		name            string
		good, fail      int
		took            time.Duration
		converged       bool
		to              time.Duration
		samples, failed int
	}{
		{"14th read", 14, 0, 0, true, 130 * time.Second, 14, 0},
		{"never", 1 << 30, 0, 0, false, 900 * time.Second, 91, 0},
		{"after two failures", 0, 2, 0, true, 20 * time.Second, 3, 2},
		{"slow reads, last chance", 91, 0, 5 * time.Second, true, 900 * time.Second, 91, 0},
		{"stuck read", 1 << 30, 0, 1000 * time.Second, false, 1000 * time.Second, 1, 0},
	} {
		fc := &fakeClock{t: time.Unix(1796400000, 0)}
		from := fc.t
		got, err := clock.WaitConverged(t.Context(), fc.reader(t, c.good, c.fail, c.took), p, fc.now, fc.sleep)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got.Converged != c.converged || !got.From.Equal(from) || got.To.Sub(from) != c.to || len(got.Samples) != c.samples {
			t.Errorf("%s: got converged %v, from %v, to %v later, %d samples", c.name, got.Converged, got.From, got.To.Sub(from), len(got.Samples))
			continue
		}
		for i, s := range got.Samples {
			if want := from.Add(time.Duration(i) * p.Interval); !s.At.Equal(want) || (s.Err != "") != (i < c.failed) || (s.Line == "") != (i < c.failed) {
				t.Errorf("%s: sample %d is %+v, want at %v", c.name, i, s, want)
			}
		}
		if ok, why := clock.Converged(got.Last, p); ok != got.Converged {
			t.Errorf("%s: last %+v gives %v, %q", c.name, got.Last, ok, why)
		}
	}
}

func TestWaitConvergedCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	fc := &fakeClock{t: time.Unix(1796400000, 0)}
	read := fc.reader(t, 1<<30, 0, 0)
	n := 0
	cancelThird := func(ctx context.Context) (clock.Tracking, error) {
		if n++; n == 3 {
			cancel()
		}
		return read(ctx)
	}
	got, err := clock.WaitConverged(ctx, cancelThird, clock.DefaultConvergeParams(), fc.now, fc.sleep)
	if !errors.Is(err, context.Canceled) || len(got.Samples) != 2 {
		t.Errorf("got %v and %d samples, want context.Canceled after 2", err, len(got.Samples))
	}

	ctx, cancel = context.WithCancel(t.Context())
	reads := 0
	count := func(ctx context.Context) (clock.Tracking, error) { reads++; return read(ctx) }
	cancelSleep := func(ctx context.Context, d time.Duration) error { cancel(); return fc.sleep(ctx, d) }
	if _, err := clock.WaitConverged(ctx, count, clock.DefaultConvergeParams(), fc.now, cancelSleep); !errors.Is(err, context.Canceled) || reads != 1 {
		t.Errorf("got %v after %d reads, want context.Canceled after 1", err, reads)
	}

	p := clock.DefaultConvergeParams()
	p.Interval = 0
	if _, err := clock.WaitConverged(t.Context(), read, p, fc.now, fc.sleep); err == nil {
		t.Error("no error for a zero interval")
	}
}

func TestWaitConvergedLast(t *testing.T) {
	fc := &fakeClock{t: time.Unix(1796400000, 0)}
	read := fc.reader(t, 1<<30, 0, 0)
	n := 0
	failLater := func(ctx context.Context) (clock.Tracking, error) {
		if n++; n > 1 {
			return clock.Tracking{}, errors.New("506 Cannot talk to daemon")
		}
		return read(ctx)
	}
	got, err := clock.WaitConverged(t.Context(), failLater, clock.DefaultConvergeParams(), fc.now, fc.sleep)
	if err != nil || got.Converged || len(got.Samples) != 91 || got.Last.Skew != 3 || got.Last.Line != tracking {
		t.Errorf("got %v, converged %v, %d samples, last %+v", err, got.Converged, len(got.Samples), got.Last)
	}
}

// A read that returns when its context ends delays giving up by at most one
// Interval.
func TestWaitConvergedHungRead(t *testing.T) {
	p := clock.DefaultConvergeParams()
	p.Interval, p.MaxWait = 100*time.Millisecond, 300*time.Millisecond
	hang := func(ctx context.Context) (clock.Tracking, error) {
		<-ctx.Done()
		return clock.Tracking{}, ctx.Err()
	}
	sleep := func(ctx context.Context, d time.Duration) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
			return nil
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	got, err := clock.WaitConverged(ctx, hang, p, time.Now, sleep)
	if err != nil || got.Converged || len(got.Samples) < 3 || got.To.Sub(got.From) > p.MaxWait+p.Interval+500*time.Millisecond {
		t.Fatalf("got %v, converged %v, %d samples, waited %v", err, got.Converged, len(got.Samples), got.To.Sub(got.From))
	}
	for i, s := range got.Samples {
		if s.Err == "" {
			t.Errorf("sample %d of a hung read has no error", i)
		}
	}
}
