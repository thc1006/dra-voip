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

package main

import (
	"io"
	"strings"
	"testing"
)

// judge -refreshed also reads the call, which judge -blocked does not.
func TestJudgeRefreshedReadsCall(t *testing.T) {
	for flag, want := range map[string]bool{"-refreshed": true, "-blocked": false} {
		var stdout strings.Builder
		run(t.Context(), []string{"judge", flag, t.TempDir()}, &stdout, io.Discard)
		if got := strings.Contains(stdout.String(), "call/call.json"); got != want {
			t.Errorf("judge %s of an empty directory names call.json: %t, want %t: %s", flag, got, want, &stdout)
		}
	}
}
