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

package g0b

import (
	"fmt"
	"io/fs"
	"strings"
)

// compaction returns the lab host's counters of memory compaction since its
// boot, which a VM's page fault can wait for, or none if they cannot be read.
func compaction() map[string]uint64 {
	b, _ := fs.ReadFile(hostRoot, "proc/vmstat")
	m := map[string]uint64{}
	for l := range strings.Lines(string(b)) {
		var name string
		var n uint64
		if _, err := fmt.Sscan(l, &name, &n); err == nil && strings.HasPrefix(name, "compact_") {
			m[name] = n
		}
	}
	return m
}
