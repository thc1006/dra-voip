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

// Package hostcheck reads the host's identity and checks, before the node
// registers, that it can see and judge the host's processes and sockets.
package hostcheck

import "github.com/thc1006/dra-voip/internal/proc"

// Check is the outcome of one startup check.
type Check struct {
	Name   string
	OK     bool
	Detail string
}

// Report is the outcome of the startup checks; the node registers only
// when it is OK. Warnings do not count.
type Report struct {
	Checks    []Check
	NetNSMode proc.NetNSMode
	Warnings  []string
}

// OK reports whether every check passed.
func (r Report) OK() bool {
	for _, c := range r.Checks {
		if !c.OK {
			return false
		}
	}
	return true
}

// isUUID reports whether s is a UUID in lowercase canonical form.
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := range len(s) {
		switch c := s[i]; i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
	}
	return true
}
