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
	"math"
	"strings"
	"testing"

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
