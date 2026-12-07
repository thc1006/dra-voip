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

package clock

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Tracking is one line of chronyc -c tracking. Times are in seconds and
// frequencies in ppm.
type Tracking struct {
	RefID          string // eight hex digits
	Name           string
	Stratum        int
	RefTime        float64 // Unix time
	SystemTime     float64 // positive when the system clock is slow
	LastOffset     float64
	RMSOffset      float64
	Frequency      float64
	ResidualFreq   float64
	Skew           float64
	RootDelay      float64
	RootDispersion float64
	UpdateInterval float64
	Leap           string
	// Line is the parsed line without its newline.
	Line string
}

// ParseTracking parses one line of chronyc -c tracking.
func ParseTracking(line string) (Tracking, error) {
	line = strings.TrimSuffix(line, "\n")
	f := strings.Split(line, ",")
	if len(f) != 14 {
		return Tracking{}, fmt.Errorf("tracking line has %d fields, want 14", len(f))
	}
	if _, err := strconv.ParseUint(f[0], 16, 32); err != nil || len(f[0]) != 8 {
		return Tracking{}, fmt.Errorf("reference ID %q is not eight hex digits", f[0])
	}
	t := Tracking{RefID: f[0], Name: f[1], Leap: f[13], Line: line}
	var err error
	if t.Stratum, err = strconv.Atoi(f[2]); err != nil {
		return Tracking{}, fmt.Errorf("stratum: %w", err)
	}
	for i, v := range []*float64{
		&t.RefTime, &t.SystemTime, &t.LastOffset, &t.RMSOffset, &t.Frequency,
		&t.ResidualFreq, &t.Skew, &t.RootDelay, &t.RootDispersion, &t.UpdateInterval,
	} {
		if *v, err = strconv.ParseFloat(f[3+i], 64); err != nil {
			return Tracking{}, fmt.Errorf("field %d: %w", 4+i, err)
		}
		if math.IsNaN(*v) || math.IsInf(*v, 0) {
			return Tracking{}, fmt.Errorf("field %d is %v", 4+i, *v)
		}
	}
	if t.Skew < 0 {
		return Tracking{}, fmt.Errorf("negative skew %v", t.Skew)
	}
	return t, nil
}

// ConvergeParams says when a VM's chrony has converged and how long to wait
// for it.
type ConvergeParams struct {
	RefID, Leap   string
	MaxSkewPPM    float64
	MaxSystemTime float64 // seconds, either sign
	Interval      time.Duration
	MaxWait       time.Duration
}

// DefaultConvergeParams returns the initial G0b values. They are provisional:
// a change needs the owner's approval.
func DefaultConvergeParams() ConvergeParams {
	return ConvergeParams{
		RefID:         "0A4E0001", // 10.78.0.1, the host on lab-mgmt
		Leap:          "Normal",
		MaxSkewPPM:    2,
		MaxSystemTime: 0.001,
		Interval:      10 * time.Second,
		MaxWait:       15 * time.Minute,
	}
}

// Converged reports whether t meets p, and if not, the first item that fails.
func Converged(t Tracking, p ConvergeParams) (bool, string) {
	// The negated comparisons fail NaN too.
	switch {
	case t.RefID != p.RefID:
		return false, fmt.Sprintf("reference ID %s, want %s", t.RefID, p.RefID)
	case t.Leap != p.Leap:
		return false, fmt.Sprintf("leap status %s, want %s", t.Leap, p.Leap)
	case !(t.Skew <= p.MaxSkewPPM):
		return false, fmt.Sprintf("skew %g ppm > %g", t.Skew, p.MaxSkewPPM)
	case !(math.Abs(t.SystemTime) <= p.MaxSystemTime):
		return false, fmt.Sprintf("system time %g s, beyond %g", t.SystemTime, p.MaxSystemTime)
	}
	return true, ""
}

// Sample is one read of a VM's chronyc -c tracking.
type Sample struct {
	At   time.Time // when the read started
	Line string
	Err  string // set when the read failed
}

// Convergence records a wait for a VM's chrony to converge.
type Convergence struct {
	From, To time.Time
	Samples  []Sample
	// Last is the last tracking read without an error.
	Last      Tracking
	Converged bool
}

// WaitConverged reads tracking every p.Interval from now() until it converges
// or p.MaxWait has passed. Each read gets p.Interval; a read that fails or
// runs out of time counts as not converged. Running out of time is not an
// error; a canceled ctx is. To is the start of the read that converged, or when
// the wait gave up, so To-From is at most MaxWait in the first case and more
// than MaxWait-Interval in the second. read must return when its context ends;
// a hung read then delays giving up by at most one Interval.
func WaitConverged(ctx context.Context, read func(context.Context) (Tracking, error), p ConvergeParams, now func() time.Time, sleep func(context.Context, time.Duration) error) (Convergence, error) {
	if p.Interval <= 0 {
		return Convergence{}, errors.New("convergence interval must be positive")
	}
	c := Convergence{From: now()}
	deadline := c.From.Add(p.MaxWait)
	for at := c.From; !at.After(deadline); at = now() {
		rctx, cancel := context.WithTimeout(ctx, p.Interval)
		t, err := read(rctx)
		cancel()
		if cerr := ctx.Err(); cerr != nil {
			return c, cerr
		}
		s := Sample{At: at}
		if err != nil {
			s.Err = err.Error()
		} else {
			s.Line, c.Last = t.Line, t
			c.Converged, _ = Converged(t, p)
		}
		c.Samples = append(c.Samples, s)
		if c.Converged {
			c.To = at
			return c, nil
		}
		next := at.Add(p.Interval)
		if next.After(deadline) {
			break
		}
		if err := sleep(ctx, next.Sub(now())); err != nil {
			return c, err
		}
	}
	c.To = now()
	return c, nil
}
