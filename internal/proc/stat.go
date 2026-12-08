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

package proc

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
)

// StartTicks returns the start time, field 22, of a /proc/<pid>/stat file.
// The command name before it may hold spaces and parentheses.
func StartTicks(stat []byte) (uint64, error) {
	i := bytes.LastIndexByte(stat, ')')
	if i < 0 {
		return 0, errors.New("proc: stat without a command name")
	}
	f := strings.Fields(string(stat[i+1:]))
	if len(f) < 20 {
		return 0, errors.New("proc: short stat")
	}
	return strconv.ParseUint(f[19], 10, 64)
}

// privateInit reports whether a /proc/<pid>/status file shows PID 1 of a
// PID namespace exactly one level below the reader's, where it is pid.
func privateInit(status string, pid int) bool {
	for line := range strings.Lines(status) {
		if v, ok := strings.CutPrefix(line, "NSpid:"); ok {
			f := strings.Fields(v)
			return len(f) == 2 && f[0] == strconv.Itoa(pid) && f[1] == "1"
		}
	}
	return false
}
