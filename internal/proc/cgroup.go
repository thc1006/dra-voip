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

import "strings"

// PodUIDsInCgroup returns the Pod UIDs that path components of a
// /proc/<pid>/cgroup file name: pod<uid> under the cgroupfs driver and
// <prefix>-pod<uid with _ for ->.slice under systemd. Prefixes, such as a
// cgroupRoot or the ../ of a cgroup namespace, do not matter.
func PodUIDsInCgroup(cg string) []string {
	var uids []string
	for line := range strings.Lines(cg) {
		f := strings.SplitN(strings.TrimSuffix(line, "\n"), ":", 3)
		if len(f) != 3 {
			continue
		}
		for c := range strings.SplitSeq(f[2], "/") {
			if uid, ok := strings.CutPrefix(c, "pod"); ok && isUID(uid, '-') {
				uids = append(uids, uid)
			} else if name, ok := strings.CutSuffix(c, ".slice"); ok {
				if i := strings.LastIndex(name, "-pod"); i >= 0 && isUID(name[i+4:], '_') {
					uids = append(uids, strings.ReplaceAll(name[i+4:], "_", "-"))
				}
			}
		}
	}
	return uids
}

// isUID reports whether s is a lowercase UUID with sep between its groups.
func isUID(s string, sep byte) bool {
	if len(s) != 36 {
		return false
	}
	for i := range len(s) {
		switch c := s[i]; i {
		case 8, 13, 18, 23:
			if c != sep {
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
