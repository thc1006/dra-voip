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

package lab

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// CPUStat is the cpu line of /proc/stat, in clock ticks.
type CPUStat struct {
	User, Nice, System, Idle, IOWait, IRQ, SoftIRQ, Steal, Guest, GuestNice uint64
}

// ParseCPUStat parses the all-CPU line of /proc/stat. Guest and GuestNice
// are optional.
func ParseCPUStat(line string) (CPUStat, error) {
	f := strings.Fields(line)
	if len(f) < 9 || f[0] != "cpu" {
		return CPUStat{}, fmt.Errorf("not a cpu line with 8 columns: %q", line)
	}
	var c CPUStat
	for i, p := range []*uint64{&c.User, &c.Nice, &c.System, &c.Idle, &c.IOWait, &c.IRQ, &c.SoftIRQ, &c.Steal, &c.Guest, &c.GuestNice} {
		if i+1 >= len(f) {
			break
		}
		v, err := strconv.ParseUint(f[i+1], 10, 64)
		if err != nil {
			return CPUStat{}, fmt.Errorf("cpu line column %d: %w", i+1, err)
		}
		*p = v
	}
	return c, nil
}

// StatSample is a cpu line and the CLOCK_REALTIME it was read at.
type StatSample struct {
	At  time.Time
	CPU CPUStat
}

// ParseStealSamples reads lines of "<CLOCK_REALTIME ns> <cpu line>". Time
// going backwards is an error.
func ParseStealSamples(r io.Reader) ([]StatSample, error) {
	var out []StatSample
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		ns, line, _ := strings.Cut(sc.Text(), " ")
		t, err := strconv.ParseInt(ns, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("line %d: time: %w", n, err)
		}
		c, err := ParseCPUStat(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		s := StatSample{At: time.Unix(0, t), CPU: c}
		if len(out) > 0 && s.At.Before(out[len(out)-1].At) {
			return nil, fmt.Errorf("line %d: time goes backwards", n)
		}
		out = append(out, s)
	}
	return out, sc.Err()
}

// Window is a maintenance window.
type Window struct {
	From, To time.Time
}

// StealWindows opens a window over each pair of adjacent samples in which
// steal is at least threshold of user, nice, system, idle, iowait, irq,
// softirq and steal together, and merges windows that touch. Guest time is
// already in user and nice, so it is not added. A pair whose sum did not
// grow, as after a reboot, is skipped.
func StealWindows(samples []StatSample, threshold float64) []Window {
	var out []Window
	for i := 1; i < len(samples); i++ {
		a, b := samples[i-1].CPU, samples[i].CPU
		// Integer differences are exact.
		d := func(x, y uint64) int64 { return int64(y - x) }
		total := d(a.User, b.User) + d(a.Nice, b.Nice) + d(a.System, b.System) + d(a.Idle, b.Idle) +
			d(a.IOWait, b.IOWait) + d(a.IRQ, b.IRQ) + d(a.SoftIRQ, b.SoftIRQ) + d(a.Steal, b.Steal)
		if total <= 0 || float64(d(a.Steal, b.Steal))/float64(total) < threshold {
			continue
		}
		w := Window{From: samples[i-1].At, To: samples[i].At}
		if n := len(out); n > 0 && !w.From.After(out[n-1].To) {
			out[n-1].To = w.To
			continue
		}
		out = append(out, w)
	}
	return out
}
