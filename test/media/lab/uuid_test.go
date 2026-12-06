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

// Python's uuid.uuid5 gives the same values.
var vmUUIDs = map[string]string{
	"cp":       "d53e25a8-fc83-5525-bf5a-1a69f1c9fc22",
	"worker-a": "7c355ab0-e830-56cc-aa5c-8b3b328b2908",
	"worker-b": "a1fe0485-5b9a-55de-8c7b-b40447deca69",
	"worker-c": "7cff7bb0-4e0f-5685-84ed-838df2b627c7",
	"ua-1":     "d786b696-68ac-5196-a6f2-b341161a39c3",
	"ua-2":     "6e4b6a9b-0d6f-54e7-a025-1d5992e153b4",
}

func TestVMUUIDVectors(t *testing.T) {
	for name, want := range vmUUIDs {
		got, err := VMUUID(name)
		if err != nil || got != want {
			t.Errorf("VMUUID(%q) = %q, %v; want %q", name, got, err, want)
		}
	}
}

func TestVMUUIDNamespace(t *testing.T) {
	// RFC 9562 NAMESPACE_URL.
	url := [16]byte{0x6b, 0xa7, 0xb8, 0x11, 0x9d, 0xad, 0x11, 0xd1, 0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8}
	if got := uuid5(url, "https://github.com/thc1006/dra-voip/lab"); got != vmNamespace {
		t.Errorf("namespace = %s; want %s", got, vmNamespace)
	}
}

func TestVMUUIDVersion(t *testing.T) {
	for name := range vmUUIDs {
		u, err := VMUUID(name)
		if err != nil {
			t.Fatal(err)
		}
		if u[14] != '5' {
			t.Errorf("%s: version %c; want 5", u, u[14])
		}
		if v := u[19]; v != '8' && v != '9' && v != 'a' && v != 'b' {
			t.Errorf("%s: variant %c; want 8 to b", u, v)
		}
	}
}

func TestVMUUIDInvalid(t *testing.T) {
	for _, name := range []string{"UA-1", "", "ua_1", "ua 1"} {
		if u, err := VMUUID(name); err == nil {
			t.Errorf("VMUUID(%q) = %q, nil; want an error", name, u)
		}
	}
}
