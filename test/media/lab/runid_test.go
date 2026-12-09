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

package lab

import "testing"

func TestNewRunID(t *testing.T) {
	a, b := NewRunID(), NewRunID()
	if !RunIDForm.MatchString(a) || !RunIDForm.MatchString(b) {
		t.Errorf("IDs %q, %q; want the form of RunIDForm", a, b)
	}
	for _, id := range []string{"", "20261209T050000Z-abc", "20261209T050000Z-ABCD", "../20261209T050000Z-abcd", "20261209T050000-abcd"} {
		if RunIDForm.MatchString(id) {
			t.Errorf("%q matches RunIDForm; want it refused", id)
		}
	}
}
