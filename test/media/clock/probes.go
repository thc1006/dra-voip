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

// Package clock reads the G0b clock probe records and bounds the offset
// between a VM's clock and the host's.
package clock

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

// Identity tells runs of a probe program apart: its boot, PID and process
// start time in clock ticks.
type Identity struct {
	BootID     string
	PID, Start int64
}

// Probe is one probe. T1 and T4 are the host's CLOCK_REALTIME ns when it
// sent the probe and got the reply, T2 and T3 the VM's when it got the probe
// and replied. Each side's step count shows whether its clock was set, not
// how often.
type Probe struct {
	Seq                int64
	T1, T2, T3, T4     int64
	StepsHost, StepsVM int64
	VM                 Identity
	// Lost marks a probe with no reply within 100 ms; only Seq, T1 and
	// StepsHost are set.
	Lost bool
}

// Final is the step counts both sides report after the last probe.
type Final struct {
	StepsHost, StepsVM int64
	VM                 Identity
	// Missing means the VM did not answer the final message; only StepsHost
	// is set.
	Missing bool
}

// Record is one host probe program's record of one VM.
type Record struct {
	Host   Identity
	Probes []Probe
	// Final is nil when the record has no final line.
	Final *Final
	// Gaps counts the sequence numbers the record skips.
	Gaps int
}

// ParseProbes parses the record the host probe program writes: a host line,
// probe and lost lines with sequence numbers from 0, and a final or
// final-missing line last. It rejects a last line without its newline.
func ParseProbes(r io.Reader) (Record, error) {
	var rec Record
	var next int64
	br := bufio.NewReader(r)
	for n := 1; ; n++ {
		line, err := br.ReadString('\n')
		if errors.Is(err, io.EOF) {
			switch {
			case line != "":
				return Record{}, fmt.Errorf("line %d: no newline", n)
			case n == 1:
				return Record{}, errors.New("no host line")
			}
			return rec, nil
		}
		if err != nil {
			return Record{}, err
		}
		if err := rec.add(n, strings.Split(strings.TrimSuffix(line, "\n"), " "), &next); err != nil {
			return Record{}, fmt.Errorf("line %d: %w", n, err)
		}
	}
}

// add parses line n, split into f; next is the lowest sequence number the
// line may have.
func (rec *Record) add(n int, f []string, next *int64) error {
	if rec.Final != nil {
		return errors.New("after the final line")
	}
	if (n == 1) != (f[0] == "host") {
		return errors.New("the host line must be the first and only one")
	}
	var v []int64
	var err error
	switch f[0] {
	case "host":
		if v, err = ints(f, 4, 1, 1); err == nil {
			rec.Host = Identity{BootID: f[1], PID: v[2], Start: v[3]}
		}
		return err
	case "final":
		if v, err = ints(f, 6, 1, 3); err == nil {
			rec.Final = &Final{StepsHost: v[1], StepsVM: v[2],
				VM: Identity{BootID: f[3], PID: v[4], Start: v[5]}}
		}
		return err
	case "final-missing":
		if v, err = ints(f, 2, 1, 0); err == nil {
			rec.Final = &Final{StepsHost: v[1], Missing: true}
		}
		return err
	case "lost":
		if v, err = ints(f, 4, 1, 0); err != nil {
			return err
		}
		v = v[1:]
		rec.Probes = append(rec.Probes, Probe{Seq: v[0], T1: v[1], StepsHost: v[2], Lost: true})
	default:
		if v, err = ints(f, 10, 0, 7); err != nil {
			return err
		}
		rec.Probes = append(rec.Probes, Probe{Seq: v[0], T1: v[1], T2: v[2], T3: v[3], T4: v[4],
			StepsHost: v[5], StepsVM: v[6], VM: Identity{BootID: f[7], PID: v[8], Start: v[9]}})
	}
	seq := v[0]
	switch {
	case seq < *next:
		return fmt.Errorf("sequence number %d after %d", seq, *next-1)
	// No number can follow it.
	case seq == math.MaxInt64:
		return fmt.Errorf("sequence number %d", seq)
	}
	rec.Gaps += int(seq - *next)
	*next = seq + 1
	return nil
}

// ints checks that f has want fields and parses f[from:] as integers into
// v[from:], except the boot ID at f[boot]; boot 0 means none.
func ints(f []string, want, from, boot int) ([]int64, error) {
	if len(f) != want {
		return nil, fmt.Errorf("%d fields, want %d", len(f), want)
	}
	v := make([]int64, len(f))
	for i := from; i < len(f); i++ {
		if boot > 0 && i == boot {
			if f[i] == "" {
				return nil, errors.New("empty boot ID")
			}
			continue
		}
		var err error
		if v[i], err = strconv.ParseInt(f[i], 10, 64); err != nil {
			return nil, err
		}
	}
	return v, nil
}
