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
	"bytes"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// TestLabVariantNetem gives a robustness run the netem of its flags.
func TestLabVariantNetem(t *testing.T) {
	got := fakeLab(t, "")
	file := filepath.Join("..", "..", "oracle", "testdata", "oracle-v1.json")
	for _, tc := range []struct {
		name  string
		flags []string
		code  int
		want  lab.Netem
	}{
		{"the design's", []string{"-purpose", "robustness"}, 0, lab.DefaultNetem},
		{"another", []string{"-purpose", "robustness", "-netem-delay-ms", "60", "-netem-jitter-ms", "20"}, 0, lab.Netem{DelayMs: 60, JitterMs: 20}},
		{"negative", []string{"-purpose", "robustness", "-netem-delay-ms", "60", "-netem-jitter-ms", "-1"}, 2, lab.Netem{}},
		{"a baseline run", []string{"-purpose", "baseline", "-netem-delay-ms", "60", "-netem-jitter-ms", "20"}, 2, lab.Netem{}},
	} {
		args := append([]string{"lab", "variant", "-case", "M20", "-variant", "port-block", "-oracle", file,
			"-state", t.TempDir(), "-out", filepath.Join(t.TempDir(), "run")}, tc.flags...)
		var stderr bytes.Buffer
		if code := run(args, &bytes.Buffer{}, &stderr); code != tc.code {
			t.Errorf("%s: exit %d, stderr %q; want %d", tc.name, code, &stderr, tc.code)
			continue
		}
		if tc.code == 0 && (got.Item == nil || got.Item.Netem == nil || *got.Item.Netem != tc.want) {
			t.Errorf("%s: item %+v, want netem %+v", tc.name, got.Item, tc.want)
		}
	}
}
