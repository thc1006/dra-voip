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

func TestCheckRel(t *testing.T) {
	for _, rel := range []string{"labctl", "ua-a/out/rec.wav", "z/1.log", "a_b.c-d"} {
		if err := checkRel(rel); err != nil {
			t.Errorf("checkRel(%q): %v", rel, err)
		}
	}
	for _, rel := range []string{"", "Rec.wav", "a b", ".hidden", "a/../b", "a//b", "/a", "a/", "-x", "ua-a/Out/rec.wav"} {
		if err := checkRel(rel); err == nil {
			t.Errorf("checkRel(%q) did not fail", rel)
		}
	}
}

func TestCheckNoEmptyDir(t *testing.T) {
	m := Manifest{{Rel: "labctl"}, {Rel: "ua-a/out/rec.wav"}}
	if err := checkNoEmptyDir([]string{"ua-a", "ua-a/out"}, m); err != nil {
		t.Error(err)
	}
	for _, dirs := range [][]string{{"z"}, {"ua-a", "ua-a/in"}, {"ua"}, {"labctl"}} {
		if err := checkNoEmptyDir(dirs, m); err == nil {
			t.Errorf("directories %q did not fail", dirs)
		}
	}
}
