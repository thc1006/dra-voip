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

package oracle

import (
	"bytes"
	"strings"
	"testing"
)

// batch returns batch i of m, the fixture's podman batch for 0 and its
// g0b batch for 1.
func batch(m map[string]any, i int) map[string]any { return m["batches"].([]any)[i].(map[string]any) }

func TestDecodeBatchRejects(t *testing.T) {
	for _, c := range []struct {
		name, want string
		f          func(m map[string]any)
	}{
		{"missing in batch", "batches[0].detection.cell.gapDb: missing", func(m map[string]any) { delete(obj(obj(batch(m, 0), "detection"), "cell"), "gapDb") }},
		{"unknown in batch", "batches[1].chrony.extra: unknown field", func(m map[string]any) { obj(batch(m, 1), "chrony")["extra"] = 1 }},
		{"missing provenance", "provenance: missing", func(m map[string]any) { delete(m, "provenance") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := Decode(bytes.NewReader(edit(t, c.f)))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err %v, want it to contain %q", err, c.want)
			}
		})
	}
}

func TestBatch(t *testing.T) {
	p, _, err := Load(fixture)
	if err != nil {
		t.Fatal(err)
	}
	for env, want := range map[string]string{"g0a-podman": "g0a-podman", "g0b": "g0b", "lab": "g0b"} {
		if b, err := p.Batch(env); err != nil || b.Name != want {
			t.Errorf("Batch(%s) = %s, %v; want %s", env, b.Name, err, want)
		}
	}
	if _, err := p.Batch("g0a-docker"); err == nil || !strings.Contains(err.Error(), "g0a-docker") {
		t.Errorf("Batch(g0a-docker): err %v", err)
	}
}
