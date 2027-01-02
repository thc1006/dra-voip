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
	"maps"
	"testing"
	"testing/fstest"
)

func TestHostGatesCompaction(t *testing.T) {
	files := hostFiles()
	files["proc/vmstat"] = &fstest.MapFile{Data: []byte("pgfault 9\ncompact_stall 7\ncompact_fail 2\n")}
	useHost(t, files)
	h, _, why := hostGates(t.Context(), builtDeps(t, newLabFake(t)))
	if want := map[string]uint64{"compact_stall": 7, "compact_fail": 2}; len(why) > 0 || !maps.Equal(h.Compaction, want) {
		t.Errorf("compaction %v, reasons %q; want %v and none", h.Compaction, why, want)
	}
}
