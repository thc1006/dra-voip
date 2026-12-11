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

package fault

import (
	"slices"
	"testing"
)

func TestPointNamesComplete(t *testing.T) {
	// The crash points of the steps, then those of state.db and of the
	// file writer.
	want := []string{
		"prepare/after-intent",
		"prepare/after-witness",
		"prepare/after-base-read",
		"prepare/after-cas",
		"prepare/cdi-write",
		"prepare/config-write",
		"prepare/readback",
		"prepare/before-commit",
		"prepare/before-reply",
		"unprepare/revoke-write",
		"unprepare/after-revoke",
		"unprepare/after-cdi-delete",
		"unprepare/after-config-delete",
		"authorize/after-intent",
		"authorize/after-cas",
		"confirm/before-write",
		"sync/after-cas",
		"heartbeat/after-cas",
		"reconcile/row5-files",
		"wid/after-chunk-reseal",
		"create/after-open",
		"create/before-rename",
		"files/after-tmp-fsync",
		"files/after-rename",
		"files/after-dir-fsync",
		"start/register-early",
		"files/after-claims-dir-fsync",
		"files/delete-own-after-abandon",
		"corrupt/after-new-db",
		"corrupt/after-swap",
		"corrupt/after-archive-rename",
		"store/commit-error-before",
		"store/commit-error-after",
		"journal/write",
		"journal/sync",
	}
	if !slices.Equal(all, want) {
		t.Errorf("points\n%q\nwant\n%q", all, want)
	}
}
