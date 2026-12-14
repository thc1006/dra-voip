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

// Package files writes a granted claim's CDI spec and config directory.
package files

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/google/uuid"
	"tags.cncf.io/container-device-interface/pkg/cdi"
	specs "tags.cncf.io/container-device-interface/specs-go"

	"github.com/thc1006/dra-voip/internal/fault"
)

// Paths on the host, and in the relay's container for MountDir and
// JournalDir.
const (
	CDIDir     = "/var/run/cdi"
	ClaimsDir  = "/var/lib/dra-voip/claims"
	JournalDir = "/var/lib/dra-voip/journal"
	MountDir   = "/etc/dra-voip"
	SocketName = "node.sock" // dra-voip-node's socket in a config directory
	// JournalName is the gate's journal in a relay's journal directory.
	JournalName = "ng.journal"
)

// CDIKind is the kind of every spec the node writes.
const CDIKind = "dra.voip/endpoint"

// CDIMode is the mode of a CDI spec file.
const CDIMode os.FileMode = 0o644

// ValidUID accepts only the lowercase canonical form of a UUID, the one
// form that file names and paths are built from.
func ValidUID(uid string) error {
	if u, err := uuid.Parse(uid); err != nil || u.String() != uid {
		return fmt.Errorf("claim UID %q is not a lowercase canonical UUID", uid)
	}
	return nil
}

// CDIFileName, CDIDevice and CDIID name a valid uid's spec file, device and ID.
func CDIFileName(uid string) string { return "dra.voip-claim-" + uid + ".json" }
func CDIDevice(uid string) string   { return "claim-" + uid }
func CDIID(uid string) string       { return CDIKind + "=" + CDIDevice(uid) }

// The spec's own types: the bytes stay the same whatever the CDI
// library's types become.
type (
	cdiSpec struct {
		Version string      `json:"cdiVersion"`
		Kind    string      `json:"kind"`
		Devices []cdiDevice `json:"devices"`
	}
	cdiDevice struct {
		Name  string   `json:"name"`
		Edits cdiEdits `json:"containerEdits"`
	}
	cdiEdits struct {
		Mounts []cdiMount `json:"mounts"`
	}
	cdiMount struct {
		HostPath      string   `json:"hostPath"`
		ContainerPath string   `json:"containerPath"`
		Options       []string `json:"options"`
	}
)

// CDISpec returns the bytes of uid's CDI spec, compact JSON ending in a
// newline, and its cdiVersion. The spec bind mounts the claim's config
// directory read-only and its journal directory read-write, both by
// directory, so a file replaced by rename shows in a running container.
func CDISpec(uid string) ([]byte, string, error) {
	if err := ValidUID(uid); err != nil {
		return nil, "", err
	}
	s := cdiSpec{Kind: CDIKind, Devices: []cdiDevice{{Name: CDIDevice(uid), Edits: cdiEdits{Mounts: []cdiMount{
		{filepath.Join(ClaimsDir, uid), MountDir, []string{"ro", "nosuid", "nodev", "noexec", "bind"}},
		{filepath.Join(JournalDir, uid), JournalDir, []string{"rw", "nosuid", "nodev", "noexec", "bind"}},
	}}}}}
	_, raw, err := encode(s)
	if err != nil {
		return nil, "", err
	}
	if s.Version, err = specs.MinimumRequiredVersion(raw); err != nil {
		return nil, "", err
	}
	b, raw, err := encode(s)
	if err != nil {
		return nil, "", err
	}
	if err := specs.ValidateVersion(raw); err != nil {
		return nil, "", err
	}
	return append(b, '\n'), s.Version, nil
}

// encode returns s and what the CDI library reads from it.
func encode(s cdiSpec) ([]byte, *specs.Spec, error) {
	b, _ := json.Marshal(s)
	raw, err := cdi.ParseSpec(b)
	return b, raw, err
}

// ReadBackCDI checks that the CDI library reads the spec at path and that
// the file's SHA-256 is want's. It returns what it read.
func ReadBackCDI(path string, want []byte) ([]byte, error) {
	if _, err := cdi.ReadSpec(path, 0); err != nil {
		return nil, err
	}
	got, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := fault.PointData(fault.PrepareReadback, got); err != nil {
		return nil, err
	}
	if g, w := sha256.Sum256(got), sha256.Sum256(want); g != w {
		return nil, fmt.Errorf("%s: read back SHA-256 %x, want %x", path, g, w)
	}
	return got, nil
}
