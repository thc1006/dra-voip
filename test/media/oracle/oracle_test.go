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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const fixture = "testdata/oracle-v1.json"

func readFixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// edit returns the fixture with f applied to its decoded JSON.
func edit(t *testing.T, f func(m map[string]any)) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(readFixture(t), &m); err != nil {
		t.Fatal(err)
	}
	f(m)
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func obj(m map[string]any, key string) map[string]any { return m[key].(map[string]any) }

func TestDecodeRoundTrip(t *testing.T) {
	b := readFixture(t)
	p, err := Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if out = append(out, '\n'); !bytes.Equal(out, b) {
		t.Errorf("re-encoded fixture differs:\n%s", out)
	}
}

func TestDecodeRejects(t *testing.T) {
	for _, c := range []struct {
		name, want string
		f          func(m map[string]any)
	}{
		{"unknown top", "extra: unknown field", func(m map[string]any) { m["extra"] = 1 }},
		{"unknown nested", "tone.extra: unknown field", func(m map[string]any) { obj(m, "tone")["extra"] = 1 }},
		{"missing top", "grid: missing", func(m map[string]any) { delete(m, "grid") }},
		{"missing nested", "tone.amplitude: missing", func(m map[string]any) { delete(obj(m, "tone"), "amplitude") }},
		{"null", "grid: must not be null", func(m map[string]any) { m["grid"] = nil }},
		{"version", "version 2", func(m map[string]any) { m["version"] = 2 }},
		{"wrong type", "tone.amplitude", func(m map[string]any) { obj(m, "tone")["amplitude"] = "8192" }},
		{"short array", "tone.frequencies: 3 elements, want 4", func(m map[string]any) { obj(m, "tone")["frequencies"] = []int{1, 2, 3} }},
		{"missing previous", "previousSHA256: missing", func(m map[string]any) { delete(m, "previousSHA256") }},
		{"missing setting", "method2: missing", func(m map[string]any) { delete(m, "method2") }},
		{"missing source", "pjmedia.plcMaxMs.source: missing", func(m map[string]any) { delete(obj(obj(m, "pjmedia"), "plcMaxMs"), "source") }},
		{"unknown source", "pjmedia.plcMaxMs.line: unknown field", func(m map[string]any) { obj(obj(m, "pjmedia"), "plcMaxMs")["line"] = 1 }},
		{"missing seed", "method2.generator.seed: missing", func(m map[string]any) { delete(obj(obj(m, "method2"), "generator"), "seed") }},
		{"null list", "assumptions: must not be null", func(m map[string]any) { m["assumptions"] = nil }},
		{"long array", "tone.frequencies: 5 elements, want 4", func(m map[string]any) { obj(m, "tone")["frequencies"] = []int{1, 2, 3, 4, 5} }},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := Decode(bytes.NewReader(edit(t, c.f)))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err %v, want it to contain %q", err, c.want)
			}
		})
	}
}

func TestDecodeMalformed(t *testing.T) {
	b := readFixture(t)
	for want, in := range map[string][]byte{
		"data after the object":   append(slices.Clip(b), "{}"...),
		"revision: appears twice": bytes.Replace(b, []byte(`"revision": 1,`), []byte(`"revision": 1, "revision": 2,`), 1),
	} {
		if _, err := Decode(bytes.NewReader(in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err %v, want it to contain %q", err, want)
		}
	}
}

func TestLoadHash(t *testing.T) {
	_, sum, err := Load(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if h := sha256.Sum256(readFixture(t)); sum != hex.EncodeToString(h[:]) {
		t.Errorf("sum %s, want %x", sum, h)
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(bad); err == nil || !strings.Contains(err.Error(), bad) {
		t.Errorf("err %v, want the path in it", err)
	}
}
