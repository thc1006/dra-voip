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
	"errors"
	"io/fs"
	"os"
	"testing"
	"testing/fstest"

	"github.com/thc1006/dra-voip/test/media/clock"
)

const current = "sys/devices/system/clocksource/clocksource0/current_clocksource"

func TestClocksource(t *testing.T) {
	got, err := clock.Clocksource(fstest.MapFS{current: {Data: []byte("kvm-clock\n")}})
	if err != nil || got != "kvm-clock" {
		t.Errorf("got %q, %v, want kvm-clock", got, err)
	}
	if got, err := clock.Clocksource(fstest.MapFS{current: {Data: []byte("\n")}}); err == nil {
		t.Errorf("got %q and no error for an empty file", got)
	}
	if got, err := clock.Clocksource(fstest.MapFS{}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("got %q, %v for a missing file", got, err)
	}
}

func TestBareMetal(t *testing.T) {
	for _, tc := range []struct {
		cpuinfo   string
		metal, ok bool
	}{
		{"model name\t: hypervisor\nflags\t\t: fpu tsc\n", true, true},
		{"flags\t\t: fpu hypervisor tsc\n", false, true},
		{"processor\t: 0\n", false, false},
	} {
		metal, err := clock.BareMetal(fstest.MapFS{"proc/cpuinfo": {Data: []byte(tc.cpuinfo)}})
		if metal != tc.metal || (err == nil) != tc.ok {
			t.Errorf("%q: got %v, %v, want %v, ok %v", tc.cpuinfo, metal, err, tc.metal, tc.ok)
		}
	}
	if metal, err := clock.BareMetal(fstest.MapFS{}); metal || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no cpuinfo: got %v, %v", metal, err)
	}
}

func TestLocalClocksource(t *testing.T) {
	got, err := clock.Clocksource(os.DirFS("/"))
	// A container may not show the clocksource. Tests never skip in CI, which sets CI to "true".
	if errors.Is(err, fs.ErrNotExist) && os.Getenv("CI") != "true" {
		t.Skipf("no clocksource in this environment: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("clocksource %s", got)
}
