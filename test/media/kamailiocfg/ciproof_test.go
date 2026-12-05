//go:build g0a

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

package kamailiocfg_test

import "testing"

// TestCIProof fails on purpose. Only the media job builds with the g0a tag,
// so this pull request shows whether that job's failure fails ci-ok.
func TestCIProof(t *testing.T) {
	t.Fatal("deliberate failure; this pull request is closed without merging")
}
