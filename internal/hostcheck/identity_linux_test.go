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

package hostcheck

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestProductUUIDFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "product_uuid")
	old := productUUIDPath
	productUUIDPath = path
	t.Cleanup(func() { productUUIDPath = old })
	if _, err := ProductUUID(); err == nil {
		t.Error("no error for a missing file")
	}
	const id = "8c6d3f0e-2b7a-4f1e-9d5c-3a2b1c0d9e8f"
	writeFile(t, path, id+"\n")
	if got, err := ProductUUID(); err != nil || got != id {
		t.Errorf("got %q, %v", got, err)
	}
	for _, bad := range []string{
		"8C6D3F0E-2B7A-4F1E-9D5C-3A2B1C0D9E8F\n",
		"8c6d3f0e2b7a4f1e9d5c3a2b1c0d9e8f\n",
		"8c6d3f0e-2b7a-4f1e-9d5c-3a2b1c0d9e8\n",
		"8c6d3f0e_2b7a-4f1e-9d5c-3a2b1c0d9e8f\n",
		"8c6d3f0e-2b7a-4f1e-9d5c-3a2b1c0d9e8g\n",
		id + "\n\n",
		" " + id + "\n",
		"",
	} {
		writeFile(t, path, bad)
		if got, err := ProductUUID(); err == nil {
			t.Errorf("%q: accepted as %q", bad, got)
		}
	}
	if id, err := BootID(); err != nil || !isUUID(id) {
		t.Errorf("boot ID %q, %v", id, err)
	}
}
