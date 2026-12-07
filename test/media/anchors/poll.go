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

// Package anchors reads the WAV size polls pjsua-wrapper records and finds
// in them the anchors that tie the recording to the polls' clock.
package anchors

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Read is one poll of the recording's size.
type Read struct {
	// Start and End are the CLOCK_REALTIME ns before and after the poll.
	Start, End int64
	// Size is in bytes, -1 while the file does not exist.
	Size int64
}

// ParsePoll parses the "START END SIZE" lines wavpoll writes. It rejects a
// last line without its newline, which a stopped writer can leave cut short,
// and a size below the one before: pjsua only appends to the recording.
func ParsePoll(r io.Reader) ([]Read, error) {
	var reads []Read
	br := bufio.NewReader(r)
	for n := 1; ; n++ {
		line, err := br.ReadString('\n')
		if errors.Is(err, io.EOF) {
			if line != "" {
				return nil, fmt.Errorf("line %d: no newline", n)
			}
			return reads, nil
		}
		if err != nil {
			return nil, err
		}
		rd, err := parseRead(strings.TrimSuffix(line, "\n"))
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		if k := len(reads); k > 0 {
			switch prev := reads[k-1]; {
			case rd.Start < prev.Start:
				return nil, fmt.Errorf("line %d: starts before line %d", n, n-1)
			case rd.Size < prev.Size:
				return nil, fmt.Errorf("line %d: size %d after %d", n, rd.Size, prev.Size)
			}
		}
		reads = append(reads, rd)
	}
}

func parseRead(line string) (Read, error) {
	f := strings.Split(line, " ")
	if len(f) != 3 {
		return Read{}, fmt.Errorf("%d fields, want 3", len(f))
	}
	var v [3]int64
	for i, s := range f {
		var err error
		if v[i], err = strconv.ParseInt(s, 10, 64); err != nil {
			return Read{}, err
		}
	}
	rd := Read{Start: v[0], End: v[1], Size: v[2]}
	switch {
	case rd.End < rd.Start:
		return Read{}, errors.New("ends before it starts")
	case rd.Size < -1:
		return Read{}, fmt.Errorf("size %d", rd.Size)
	}
	return rd, nil
}
