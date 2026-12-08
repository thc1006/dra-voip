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

package files

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tags.cncf.io/container-device-interface/pkg/cdi"
)

const testUID = "3f1e2d4c-5b6a-4978-8c9d-0e1f2a3b4c5d"

func TestValidUID(t *testing.T) {
	if err := ValidUID(testUID); err != nil {
		t.Errorf("ValidUID(%q) = %v", testUID, err)
	}
	for _, uid := range []string{
		"",
		"../x",
		strings.ToUpper(testUID),
		strings.ReplaceAll(testUID, "-", ""),
		"{" + testUID + "}",
		"urn:uuid:" + testUID,
		testUID + "/..",
		testUID[:35],
	} {
		if ValidUID(uid) == nil {
			t.Errorf("ValidUID(%q) = nil", uid)
		}
	}
}

func TestCDINames(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{CDIFileName(testUID), "dra.voip-claim-" + testUID + ".json"},
		{CDIDevice(testUID), "claim-" + testUID},
		{CDIID(testUID), "dra.voip/endpoint=claim-" + testUID},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

func TestCDISpecVersion(t *testing.T) {
	b, v, err := CDISpec(testUID)
	if err != nil {
		t.Fatal(err)
	}
	if v != "0.3.0" {
		t.Errorf("cdiVersion %q, want 0.3.0", v)
	}
	want := `{"cdiVersion":"0.3.0","kind":"dra.voip/endpoint","devices":[{"name":"claim-` + testUID +
		`","containerEdits":{"mounts":[{"hostPath":"/var/lib/dra-voip/claims/` + testUID +
		`","containerPath":"/etc/dra-voip","options":["ro","nosuid","nodev","noexec","bind"]},` +
		`{"hostPath":"/var/lib/dra-voip/journal/` + testUID +
		`","containerPath":"/var/lib/dra-voip/journal","options":["rw","nosuid","nodev","noexec","bind"]}]}}]}` + "\n"
	if string(b) != want {
		t.Errorf("spec\n%s\nwant\n%s", b, want)
	}
	if _, _, err := CDISpec("../x"); err == nil {
		t.Error("CDISpec accepted a bad UID")
	}
}

func TestCDIMountOptions(t *testing.T) {
	b, _, err := CDISpec(testUID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := cdi.ParseSpec(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw.Devices) != 1 || raw.Devices[0].Name != CDIDevice(testUID) {
		t.Fatalf("devices %+v", raw.Devices)
	}
	ms := raw.Devices[0].ContainerEdits.Mounts
	want := []struct {
		host, ctr string
		opts      []string
	}{
		{"/var/lib/dra-voip/claims/" + testUID, "/etc/dra-voip", []string{"ro", "nosuid", "nodev", "noexec", "bind"}},
		{"/var/lib/dra-voip/journal/" + testUID, "/var/lib/dra-voip/journal", []string{"rw", "nosuid", "nodev", "noexec", "bind"}},
	}
	if len(ms) != len(want) {
		t.Fatalf("%d mounts, want %d", len(ms), len(want))
	}
	for i, w := range want {
		m := ms[i]
		if m.HostPath != w.host || m.ContainerPath != w.ctr || !slices.Equal(m.Options, w.opts) || m.Type != "" {
			t.Errorf("mount %d = %+v, want %+v", i, *m, w)
		}
	}
}

func TestReadBackMismatchNoCommit(t *testing.T) {
	b, _, err := CDISpec(testUID)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), CDIFileName(testUID))
	write := func(data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(b)
	if _, err := ReadBackCDI(path, b); err != nil {
		t.Fatalf("same bytes: %v", err)
	}
	// Still a valid spec, one byte off.
	write([]byte(strings.Replace(string(b), "/etc/dra-voip", "/etc/dra-voiq", 1)))
	if _, err := ReadBackCDI(path, b); err == nil {
		t.Error("changed byte passed")
	}
	// The same bytes as want, but not a spec the library accepts.
	bad := []byte(`{"cdiVersion":"0.3.0","kind":"dra.voip/endpoint","devices":[]}`)
	write(bad)
	if _, err := ReadBackCDI(path, bad); err == nil {
		t.Error("spec without devices passed")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBackCDI(path, b); err == nil {
		t.Error("missing file passed")
	}
}
