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

package plan

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeVirsh puts a virsh on PATH that prints uuid for the domain lab-w1,
// fails as virsh does for any other domain, and is long-winded about noisy.
func fakeVirsh(t *testing.T, uuid string) {
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"[ \"$3\" = noisy ] && { printf '%0800d' 0 >&2; exit 1; }\n" +
		"[ \"$*\" = 'domuuid --domain lab-w1' ] || { echo \"error: failed to get domain '$3'\" >&2; exit 1; }\n" +
		"printf '%s\\n\\n' " + uuid + "\n"
	if err := os.WriteFile(filepath.Join(dir, "virsh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

func TestEnrollSourcesAgree(t *testing.T) {
	file := filepath.Join(t.TempDir(), "product_uuid")
	if err := os.WriteFile(file, []byte(uuidA+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeVirsh(t, uuidA)
	for _, tc := range []struct {
		from, source, system string
		ok                   bool
	}{
		{"virsh", "lab-w1", uuidA, true},
		{"file", file, uuidA, true},
		{"virsh", "lab-w1", uuidB, false},
		{"file", file, uuidB, false},
	} {
		m, err := MachineUUID(t.Context(), tc.from, tc.source)
		if err != nil {
			t.Fatal(err)
		}
		c := newFake()
		c.system["w1"] = tc.system
		if err := Enroll(t.Context(), c, opts(m)); (err == nil) != tc.ok || (len(c.records) == 1) != tc.ok {
			t.Errorf("%s, systemUUID %s: err %v, %d records", tc.from, tc.system, err, len(c.records))
		}
	}
}

func TestMachineUUIDRejects(t *testing.T) {
	fakeVirsh(t, uuidA)
	file := filepath.Join(t.TempDir(), "product_uuid")
	if err := os.WriteFile(file, []byte(uuidA), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range [][2]string{
		{"virsh", "other-domain"},
		{"file", file + ".missing"},
		{"bmc", file},
	} {
		if m, err := MachineUUID(t.Context(), tc[0], tc[1]); err == nil {
			t.Errorf("%s %q: %q, want an error", tc[0], tc[1], m)
		}
	}
}

func TestMachineUUIDVirshReason(t *testing.T) {
	fakeVirsh(t, uuidA)
	_, err := MachineUUID(t.Context(), "virsh", "lab-w9")
	if err == nil || !strings.HasSuffix(err.Error(), "exit status 1: error: failed to get domain 'lab-w9'") {
		t.Errorf("unknown domain: %v", err)
	}
	_, err = MachineUUID(t.Context(), "virsh", "noisy")
	if err == nil || strings.Count(err.Error(), "0") != maxStderr {
		t.Errorf("noisy virsh: %d bytes of stderr kept", strings.Count(fmt.Sprint(err), "0"))
	}
}
