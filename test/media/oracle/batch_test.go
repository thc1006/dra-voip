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
		{"g0a epsilon", "batches[0]: epsilonRelMs: only the g0b batch has it", func(m map[string]any) { batch(m, 0)["epsilonRelMs"] = 20 }},
		{"g0a kernel", "batches[0]: kernel: only the g0b batch has it", func(m map[string]any) { batch(m, 0)["kernel"] = batch(m, 1)["kernel"] }},
		{"g0a clock assumptions", "batches[0]: clockAssumptions: only the g0b batch has it", func(m map[string]any) { batch(m, 0)["clockAssumptions"] = []string{"a"} }},
		{"g0b no epsilon", "batches[1]: epsilonRelMs: missing in the g0b batch", func(m map[string]any) { delete(batch(m, 1), "epsilonRelMs") }},
		{"g0b no kernel", "batches[1]: kernel: missing in the g0b batch", func(m map[string]any) { delete(batch(m, 1), "kernel") }},
		{"g0b no r", "batches[1]: r: missing in the g0b batch", func(m map[string]any) { delete(batch(m, 1), "r") }},
		{"podman ct rules", "g0a-podman needs a netns without ct rules", func(m map[string]any) { obj(batch(m, 0), "hostState")["ctRules"] = true }},
		{"podman NAT chain", "g0a-podman needs a netns without ct rules or a NAT chain", func(m map[string]any) { obj(batch(m, 0), "hostState")["natChain"] = true }},
		{"unknown batch", `batches[1]: unknown batch "g0c"`, func(m map[string]any) { batch(m, 1)["name"] = "g0c" }},
		{"repeated batch", `batches[1]: batch "g0a-podman" appears twice`, func(m map[string]any) { m["batches"] = []any{batch(m, 0), batch(m, 0)} }},
		{"environments", `g0b serves ["g0b"], want ["g0b" "lab"]`, func(m map[string]any) { batch(m, 1)["environments"] = []string{"g0b"} }},
		{"no batches", "batches: empty", func(m map[string]any) { m["batches"] = []any{} }},
		{"g0a null epsilon", "batches[0].epsilonRelMs: empty, leave it out", func(m map[string]any) { batch(m, 0)["epsilonRelMs"] = nil }},
		{"g0a null kernel", "batches[0].kernel: empty, leave it out", func(m map[string]any) { batch(m, 0)["kernel"] = nil }},
		{"g0a no clock assumptions", "batches[0].clockAssumptions: empty, leave it out", func(m map[string]any) { batch(m, 0)["clockAssumptions"] = []string{} }},
		{"missing in batch", "batches[0].detection.cell.gapDb: missing", func(m map[string]any) { delete(obj(obj(batch(m, 0), "detection"), "cell"), "gapDb") }},
		{"unknown in batch", "batches[1].chrony.extra: unknown field", func(m map[string]any) { obj(batch(m, 1), "chrony")["extra"] = 1 }},
		{"partial batch pjmedia", "batches[1].pjmedia.jbMaxMs: missing", func(m map[string]any) {
			batch(m, 1)["pjmedia"] = map[string]any{"jbDiscard": obj(m, "pjmedia")["jbDiscard"]}
		}},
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

// TestDecodeMapRepeatedKey repeats a direction and a host: readers in
// other languages may keep either value.
func TestDecodeMapRepeatedKey(t *testing.T) {
	b := readFixture(t)
	for _, c := range []struct{ old, new, want string }{
		{`"ua-a/relay-1/ua-b": 4.5,`, `"ua-a/relay-1/ua-b": 4.5, "ua-a/relay-1/ua-b": 2,`, "batches[0].dDirMs.ua-a/relay-1/ua-b: appears twice"},
		{`"lab-host": "6.12.88+deb13-amd64"`, `"lab-host": "6.12.88+deb13-amd64", "lab-host": "6.1"`, "batches[1].kernel.expectedRelease.lab-host: appears twice"},
	} {
		in := bytes.Replace(b, []byte(c.old), []byte(c.new), 1)
		if bytes.Equal(in, b) {
			t.Fatalf("%s not in the fixture", c.old)
		}
		if _, err := Decode(bytes.NewReader(in)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("err %v, want %q", err, c.want)
		}
	}
}

func TestBatchPjmedia(t *testing.T) {
	p, _, err := Load(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.BatchPjmedia(p.Batches[1]); got != p.Pjmedia {
		t.Errorf("BatchPjmedia(g0b) without its own = %+v, want the top-level %+v", got, p.Pjmedia)
	}
	m := p.Pjmedia
	m.JBDiscard.Value = "PJMEDIA_JB_DISCARD_NONE"
	p.Batches[1].Pjmedia = &m
	if got := p.BatchPjmedia(p.Batches[1]); got != m {
		t.Errorf("BatchPjmedia(g0b) = %+v, want its own %+v", got, m)
	}
	if got := p.BatchPjmedia(p.Batches[0]); got != p.Pjmedia {
		t.Errorf("BatchPjmedia(g0a-podman) = %+v, want the top-level %+v", got, p.Pjmedia)
	}
}
