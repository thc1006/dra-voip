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

// Package sippout reads the CSV files that SIPp 3.8.1 writes with
// -trace_stat, -trace_rtp_rtt and -trace_probe_tags.
package sippout

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// Stat is one row of -trace_stat.
type Stat struct {
	At time.Time
	// Outgoing counts the calls started since the row before.
	Outgoing int
	Current  int
	// Successful and Failed count the calls ended since the start.
	Successful int
	Failed     int
}

// RTT is one row of -trace_rtp_rtt: a call's probe stream over the
// whole call when Window is 0, else over the window ending at the row.
type RTT struct {
	Call                      int
	Window                    time.Duration
	Sent, Matched             int
	Duplicates, Late, Missing int
	Avg, Max                  time.Duration
	Tag                       uint64
}

// Tag is one row of -trace_probe_tags: the probe tag an echoing call
// received.
type Tag struct {
	Tag     uint64
	Packets int
	CallID  string
}

// ReadStat reads a -trace_stat file.
func ReadStat(r io.Reader) ([]Stat, error) {
	var out []Stat
	err := read(r, func(f fields) {
		out = append(out, Stat{
			At:         f.time("CurrentTime"),
			Outgoing:   f.int("OutgoingCall(P)"),
			Current:    f.int("CurrentCall"),
			Successful: f.int("SuccessfulCall(C)"),
			Failed:     f.int("FailedCall(C)"),
		})
	})
	return out, err
}

// ReadRTT reads a -trace_rtp_rtt file. With an error it returns the rows
// before the line that it could not read.
func ReadRTT(r io.Reader) ([]RTT, error) {
	var out []RTT
	err := read(r, func(f fields) {
		r := RTT{
			Call:       f.int("call"),
			Window:     time.Duration(f.int("window_ms")) * time.Millisecond,
			Sent:       f.int("sent"),
			Matched:    f.int("matched"),
			Duplicates: f.int("duplicates"),
			Late:       f.int("late"),
			Missing:    f.int("missing"),
			Avg:        f.ms("avg_ms"),
			Max:        f.ms("max_ms"),
			Tag:        f.uint("tag"),
		}
		if *f.err == nil {
			out = append(out, r)
		}
	})
	return out, err
}

// ReadTags reads a -trace_probe_tags file.
func ReadTags(r io.Reader) ([]Tag, error) {
	var out []Tag
	err := read(r, func(f fields) {
		out = append(out, Tag{Tag: f.uint("tag"), Packets: f.int("packets"), CallID: f.str("call_id")})
	})
	return out, err
}

// fields is one row, read by column name; the first failure sticks.
type fields struct {
	row    int
	header map[string]int
	values []string
	err    *error
}

func (f fields) str(name string) string {
	i, ok := f.header[name]
	switch {
	case *f.err != nil:
	case !ok:
		*f.err = fmt.Errorf("no column %q", name)
	case i >= len(f.values):
		*f.err = fmt.Errorf("row %d: no %s", f.row, name)
	default:
		return f.values[i]
	}
	return ""
}

func (f fields) parse(name string, conv func(string) error) {
	if s := f.str(name); *f.err == nil && conv(s) != nil {
		*f.err = fmt.Errorf("row %d: %s %q", f.row, name, s)
	}
}

func (f fields) int(name string) (n int) {
	f.parse(name, func(s string) (err error) { n, err = strconv.Atoi(s); return })
	return n
}

func (f fields) uint(name string) (n uint64) {
	f.parse(name, func(s string) (err error) { n, err = strconv.ParseUint(s, 10, 64); return })
	return n
}

func (f fields) ms(name string) (d time.Duration) {
	f.parse(name, func(s string) error {
		v, err := strconv.ParseFloat(s, 64)
		d = time.Duration(v * float64(time.Millisecond))
		return err
	})
	return d
}

// time reads a stat time: date, clock and Unix seconds, tab-separated.
func (f fields) time(name string) (t time.Time) {
	f.parse(name, func(s string) error {
		sec, us, _ := strings.Cut(s[strings.LastIndexByte(s, '\t')+1:], ".")
		a, err := strconv.ParseInt(sec, 10, 64)
		if err != nil {
			return err
		}
		b, err := strconv.ParseInt(us, 10, 64)
		t = time.Unix(a, b*1000)
		return err
	})
	return t
}

// read calls row for each line after the header of a ;-separated file.
// A last line without its newline is one SIPp was still writing: read
// returns an error for it after the lines before.
func read(r io.Reader, row func(fields)) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	lines := strings.Split(string(b), "\n")
	last := lines[len(lines)-1]
	lines = lines[:len(lines)-1]
	if len(lines) == 0 {
		return fmt.Errorf("no header")
	}
	header := map[string]int{}
	for i, name := range strings.Split(lines[0], ";") {
		header[name] = i
	}
	for i, l := range lines[1:] {
		row(fields{row: i + 2, header: header, values: strings.Split(l, ";"), err: &err})
		if err != nil {
			return err
		}
	}
	if last != "" {
		return fmt.Errorf("the last line has no newline")
	}
	return nil
}
