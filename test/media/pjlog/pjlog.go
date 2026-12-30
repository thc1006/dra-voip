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

// Package pjlog reads the log and stdout of pjsua 2.18 in a G0 call.
package pjlog

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// Line is one log entry: a timestamped line and the lines after it that
// have no time of their own, such as a logged SIP message.
type Line struct {
	At     time.Time
	Sender string
	// Text is the message after the thread switch mark and the indent
	// dots, with each continuation line appended after a newline.
	Text string
}

// The default decoration of pjsua_core.c: "HH:MM:SS.mmm", a space, the
// sender right-aligned in PJ_LOG_SENDER_WIDTH (22) columns and cut to it, a
// space, a thread switch mark (' ' or '!') and the indent dots.
const (
	senderWidth = 22
	senderAt    = len("00:00:00.000 ")
	markAt      = senderAt + senderWidth + 1
)

// Parse reads a log that pjsua wrote with TZ=UTC. The log has no date, so
// each line takes the UTC date of ref, moved by a day when that leaves it
// more than 12 hours from ref; ref should be the last captured packet of
// the call. At a line that does not parse, or a last one cut inside its time,
// it returns the lines before it with the error.
func Parse(r io.Reader, ref time.Time) ([]Line, error) {
	y, mo, d := ref.UTC().Date()
	day := time.Date(y, mo, d, 0, 0, 0, 0, time.UTC)
	var out []Line
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	ended := true // whether the line has its newline
	sc.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		n, token, err := bufio.ScanLines(data, atEOF)
		ended = n == 0 || data[n-1] == '\n'
		return n, token, err
	})
	for n := 1; sc.Scan(); n++ {
		s := sc.Text()
		// A shorter line is the start of a time if the rest of one completes it.
		if zero := "00:00:00.000 "; !ended && len(s) < senderAt && timed(s+zero[len(s):]) {
			return out, fmt.Errorf("line %d: cut inside its time", n)
		}
		if !timed(s) {
			if len(out) == 0 {
				return nil, fmt.Errorf("line %d: continuation before any timed line", n)
			}
			out[len(out)-1].Text += "\n" + s
			continue
		}
		l, err := parseLine(s, day, ref)
		if err != nil {
			return out, fmt.Errorf("line %d: %w", n, err)
		}
		out = append(out, l)
	}
	return out, sc.Err()
}

// timed reports whether s starts with "dd:dd:dd.ddd ".
func timed(s string) bool {
	if len(s) < senderAt {
		return false
	}
	for i, c := range []byte(s[:senderAt]) {
		switch i {
		case 2, 5:
			if c != ':' {
				return false
			}
		case 8:
			if c != '.' {
				return false
			}
		case senderAt - 1:
			if c != ' ' {
				return false
			}
		default:
			if c < '0' || c > '9' {
				return false
			}
		}
	}
	return true
}

func parseLine(s string, day, ref time.Time) (Line, error) {
	h, m, sec, ms := num(s[0:2]), num(s[3:5]), num(s[6:8]), num(s[9:12])
	if h > 23 || m > 59 || sec > 59 {
		return Line{}, fmt.Errorf("time %s out of range", s[:12])
	}
	if len(s) < markAt+1 || s[markAt-1] != ' ' || (s[markAt] != ' ' && s[markAt] != '!') {
		return Line{}, errors.New("not the default pjsua decoration")
	}
	sender := strings.TrimLeft(s[senderAt:senderAt+senderWidth], " ")
	if sender == "" {
		return Line{}, errors.New("no sender")
	}
	at := day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute +
		time.Duration(sec)*time.Second + time.Duration(ms)*time.Millisecond)
	switch d := at.Sub(ref); {
	case d > 12*time.Hour:
		at = at.AddDate(0, 0, -1)
	case d < -12*time.Hour:
		at = at.AddDate(0, 0, 1)
	}
	return Line{At: at, Sender: sender, Text: strings.TrimLeft(s[markAt+1:], ".")}, nil
}

func num(s string) int {
	n := 0
	for _, c := range []byte(s) {
		n = 10*n + int(c-'0')
	}
	return n
}
