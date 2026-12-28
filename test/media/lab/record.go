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

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/bridgenf"
)

// ResidueSummary is the public record of a residue check. Violations are
// fixed codes such as lab-table-present, never names from the host; the
// full Residue, whose notes name other tables and files, stays private,
// and FullSHA256 is the SHA-256 of that file.
type ResidueSummary struct {
	Schema     int      `json:"schema"`
	BuildID    string   `json:"buildID"`
	Violations []string `json:"violations"`
	Notes      int      `json:"notes"`
	FullSHA256 string   `json:"fullSHA256"`
}

// HostRole is the only name a build record gives the lab host.
const HostRole = "lab-host"

// UpPhases are the phases of labctl up, in order.
func UpPhases() []string {
	return []string{"prereq", "boot-files", "disks", "seeds", "networks", "table", "injector", "domains", "first-boot", "cluster", "images", "checks", "snapshot"}
}

// RebuildPhases are the phases rebuild adds to those of up.
func RebuildPhases() []string { return []string{"down", "residue", "m01"} }

// BuildRecord is builds/<buildID>/build.json, copied byte for byte to the
// evidence directory, so it names no host, user or home directory. Commit
// is the full object ID; Describe is for people only. A failure is told
// only by the Error of its Phase.
type BuildRecord struct {
	Schema       int       `json:"schema"`
	BuildID      string    `json:"buildID"`
	Commit       string    `json:"commit"`
	ObjectFormat string    `json:"objectFormat"`
	Describe     string    `json:"describe"`
	Dirty        bool      `json:"dirty"`
	HostRole     string    `json:"hostRole"`
	Start        time.Time `json:"start"`
	End          time.Time `json:"end"`
	BaseImage    struct {
		Name   string `json:"name"`
		SHA512 string `json:"sha512"`
	} `json:"baseImage"`
	KeySHA256   string    `json:"keySHA256"`
	KeyExpiry   time.Time `json:"keyExpiry"`
	EtcBaseline struct {
		Files  int    `json:"files"`
		SHA256 string `json:"sha256"`
	} `json:"etcBaseline"`
	Grub           GrubEntry         `json:"grub"`
	Boot           Boot              `json:"boot"`
	DiskCache      string            `json:"diskCache,omitempty"`
	KernelSHA256   string            `json:"kernelSHA256"`
	InitrdSHA256   string            `json:"initrdSHA256"`
	VMs            []VMRecord        `json:"vms"`
	Versions       Versions          `json:"versions"`
	HostStates     []HostState       `json:"hostStates"`
	Checks         []Check           `json:"checks"`
	AppArmorFirst  map[string]string `json:"appArmorFirst"`
	Networks       []NetRecord       `json:"networks"`
	Images         []ImageRef        `json:"images"`
	Forwarding     []ForwardRead     `json:"forwarding"`
	AptHoldsBefore []string          `json:"aptHoldsBefore"`
	AptHoldsAdded  []string          `json:"aptHoldsAdded"`
	AptHoldSet     []Deb             `json:"aptHoldSet"`
	Phases         []Phase           `json:"phases"`
	Snapshot       string            `json:"snapshot"`

	// NetworkFiles is the SHA-256 of each VM's netplan and networkd files
	// after its first boot, by VM and path.
	NetworkFiles map[string]map[string]string `json:"networkFiles,omitempty"`
}

// HostState is one read of the lab host. The host's nft tables are
// someone else's settings, so only their count and the SHA-256 of their
// list are here; the list stays in builds/<buildID>/host/. Phase is
// before:<phase> or after:<phase>.
type HostState struct {
	At              time.Time      `json:"at"`
	Phase           string         `json:"phase"`
	TableCount      int            `json:"tableCount"`
	TablesSHA256    string         `json:"tablesSHA256"`
	RulesetSHA256   string         `json:"rulesetSHA256"`
	IPRuleSHA256    string         `json:"ipRuleSHA256"`
	Table52SHA256   string         `json:"table52SHA256"`
	Bridge          bridgenf.State `json:"bridge"`
	Kernel          KernelState    `json:"kernel"`
	Libvirt         string         `json:"libvirt"`
	QEMU            string         `json:"qemu"`
	AptHolds        []string       `json:"aptHolds"`
	IPv4Forward     int            `json:"ipv4Forward"`
	MemAvailableKiB int64          `json:"memAvailableKiB"`
	Free            []MountFree    `json:"free"`
}

// MountFree is the free space of one mount. Roles are which of image,
// state and evidence are on it; its path is not recorded.
type MountFree struct {
	Roles      []string `json:"roles"`
	AvailKiB   int64    `json:"availKiB"`
	InodesFree int64    `json:"inodesFree"`
}

// VMRecord is what a build found in one VM.
type VMRecord struct {
	Name        string        `json:"name"`
	Domain      string        `json:"domain"`
	UUID        string        `json:"uuid"`
	MgmtMAC     string        `json:"mgmtMAC"`
	MediaMAC    string        `json:"mediaMAC"`
	MgmtTap     string        `json:"mgmtTap"`
	MediaTap    string        `json:"mediaTap"`
	Boot        BootRecord    `json:"boot"`
	Clocksource string        `json:"clocksource"`
	GenID       bool          `json:"genid"`
	DpkgSHA256  string        `json:"dpkgSHA256"`
	Modules     []string      `json:"modules"`
	Packages    PackageRecord `json:"packages"`
	Secrets     []SecretFile  `json:"secrets"`
}

// PackageRecord is where a VM's packages came from, by layer: the signed
// InRelease of each source, the deb hashes the index declares, and what
// dpkg has installed. A layer that could not be read stays empty.
type PackageRecord struct {
	InRelease      map[string]string `json:"inRelease"`
	Debs           []Deb             `json:"debs"`
	Installed      []Deb             `json:"installed"`
	KeyFingerprint string            `json:"keyFingerprint"`
	KeyBytesSHA256 string            `json:"keyBytesSHA256"`
	KeyExpiry      time.Time         `json:"keyExpiry"`
	KubeadmImages  []ImageRef        `json:"kubeadmImages"`
}

// Deb is one Debian package.
type Deb struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Arch    string `json:"arch"`
	SHA256  string `json:"sha256"`
}

// SecretFile is the mode and owner of a file that holds a key or token.
type SecretFile struct {
	Name string `json:"name"`
	Mode uint32 `json:"mode"`
	UID  uint32 `json:"uid"`
	GID  uint32 `json:"gid"`
	When string `json:"when"`
}

// NetRecord is a libvirt network, its UUID and its bridge device.
type NetRecord struct {
	Name   string `json:"name"`
	UUID   string `json:"uuid"`
	Bridge string `json:"bridge"`
}

// ForwardRead is net.ipv4.ip_forward on the host at a phase.
type ForwardRead struct {
	Phase string `json:"phase"`
	Value int    `json:"value"`
}

// ImageRef is a container image of the lab. The three digests are of
// different objects, each with its sha256: prefix: the multi-platform
// index, the amd64 manifest and the image config, which is podman's image
// ID and CRI's ImageId. Kind is archive or registry.
type ImageRef struct {
	Name           string   `json:"name"`
	Ref            string   `json:"ref"`
	Kind           string   `json:"kind"`
	ConfigDigest   string   `json:"configDigest"`
	ManifestDigest string   `json:"manifestDigest"`
	IndexDigest    string   `json:"indexDigest"`
	Archive        string   `json:"archive"`
	ArchiveSHA256  string   `json:"archiveSHA256"`
	RepoDigests    []string `json:"repoDigests"`
	Target         Role     `json:"target"`
}

// Phase is one step of a build or rebuild. Seconds is from the monotonic
// clock; Start and End, in UTC, are only a record.
type Phase struct {
	Name    string    `json:"name"`
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	Seconds float64   `json:"seconds"`
	OK      bool      `json:"ok"`
	Error   string    `json:"error,omitempty"`
	Lows    *Lows     `json:"lows,omitempty"`
}

// Lows are the least memory and free space the lab host had in a phase of
// up, by the role of the directory, and its highest 1 minute load, over
// Samples a second apart.
type Lows struct {
	Samples         int              `json:"samples"`
	MemAvailableKiB int64            `json:"memAvailableKiB"`
	FreeKiB         map[string]int64 `json:"freeKiB"`
	MaxLoad1        float64          `json:"maxLoad1"`
}

// MarshalJSON refuses a phase name that is not one of up or rebuild.
func (p Phase) MarshalJSON() ([]byte, error) {
	if !slices.Contains(UpPhases(), p.Name) && !slices.Contains(RebuildPhases(), p.Name) {
		return nil, fmt.Errorf("unknown phase %q", p.Name)
	}
	type plain Phase
	return json.Marshal(plain(p))
}

// Check is one build check.
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

func (r BuildRecord) check() error {
	switch {
	case !objectID.MatchString(r.Commit):
		return fmt.Errorf("commit %q is not 64 lowercase hex digits", r.Commit)
	case r.ObjectFormat != "sha256":
		return fmt.Errorf("object format %q is not sha256", r.ObjectFormat)
	case r.HostRole != HostRole:
		return fmt.Errorf("host role %q is not %s", r.HostRole, HostRole)
	case strings.Contains(r.BaseImage.Name, "/"):
		return fmt.Errorf("base image name %q is a path", r.BaseImage.Name)
	}
	for _, h := range r.HostStates {
		when, phase, _ := strings.Cut(h.Phase, ":")
		if (when != "before" && when != "after") || !slices.Contains(append(UpPhases(), RebuildPhases()...), phase) {
			return fmt.Errorf("host state phase %q is not before: or after: a phase", h.Phase)
		}
	}
	return nil
}

// writeRecordData writes a record; tests replace it to fail a write.
var writeRecordData = (*os.File).Write

// WriteRecord writes v as indented JSON to path through a temporary file
// in the same directory, so path holds the old record or the new one.
// A BuildRecord that fails its checks is not written.
func WriteRecord(path string, v any) error {
	if c, ok := v.(interface{ check() error }); ok {
		if err := c.check(); err != nil {
			return err
		}
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	_, err = writeRecordData(f, b.Bytes())
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	_ = os.Remove(f.Name()) // gone after a rename
	if err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}
