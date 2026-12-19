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

package sip

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// SIPLine is a line of a scripted UA's sip.log: a message it sent or
// received, by its start line and CSeq.
type SIPLine struct {
	At     time.Time
	Sent   bool
	Start  string
	Status int // 0 for a request
	CSeq   uint32
	Method string // the CSeq's
}

// ReadSIPLog reads the sip.log at path. Each line holds a time in RFC
// 3339, send or recv, the start line and the CSeq in parentheses.
func ReadSIPLog(path string) ([]SIPLine, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ls []SIPLine
	for i, line := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		if line == "" {
			continue
		}
		at, rest, _ := strings.Cut(line, " ")
		dir, rest, _ := strings.Cut(rest, " ")
		j := strings.LastIndex(rest, " (")
		if j < 0 || !strings.HasSuffix(rest, ")") || (dir != "send" && dir != "recv") {
			return nil, fmt.Errorf("%s line %d: no send or recv, start line and CSeq", path, i+1)
		}
		l := SIPLine{Sent: dir == "send", Start: rest[:j]}
		var errs [3]error
		l.At, errs[0] = time.Parse(time.RFC3339Nano, at)
		cseq := strings.Fields(rest[j+2 : len(rest)-1])
		if len(cseq) != 2 {
			cseq = []string{"", ""}
		}
		var n uint64
		n, errs[1] = strconv.ParseUint(cseq[0], 10, 32)
		l.CSeq, l.Method = uint32(n), cseq[1]
		if code, ok := strings.CutPrefix(l.Start, "SIP/2.0 "); ok {
			l.Status, errs[2] = strconv.Atoi(code[:min(3, len(code))])
		}
		if err := errors.Join(errs[:]...); err != nil {
			return nil, fmt.Errorf("%s line %d: %w", path, i+1, err)
		}
		ls = append(ls, l)
	}
	return ls, nil
}
