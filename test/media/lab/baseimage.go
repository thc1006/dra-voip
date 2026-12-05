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

// The grub.cfg reader here knows only the pinned base image, whose default
// entry is 0. It is not a GRUB interpreter.

package lab

import (
	"bytes"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
)

// The Debian 13 cloud image that every lab VM starts from. The SHA512 is
// from SHA512SUMS in the same directory, which is not signed.
const (
	BaseImageName   = "debian-13-genericcloud-amd64-20261130-2678.qcow2"
	BaseImageURL    = "https://cloud.debian.org/images/cloud/trixie/20261130-2678/" + BaseImageName
	BaseImageSHA512 = "f5bb8e84eb2b99de53f38b2cfaad68364bdcebace3007235c367678f03b628d1" +
		"8b09fc20ee214c25c85a6f3e6eb4cdb68fce9978337e8939ca1f35d76ecf8407"
)

// FileSHA512 returns the hex SHA-512 of the file at path.
func FileSHA512(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }() // read-only
	h := sha512.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// NormalizeCmdline strips leading and trailing spaces, tabs and newlines
// from a kernel command line, such as /proc/cmdline, and keeps the rest.
func NormalizeCmdline(s string) string {
	return strings.Trim(s, " \t\n")
}

// isBlank is what separates grub.cfg words: space and tab, as in the image.
func isBlank(r rune) bool { return r == ' ' || r == '\t' }

// GrubEntry is the boot of a grub.cfg menu entry, with paths inside the
// image.
type GrubEntry struct {
	Kernel, Initrd, Cmdline string
}

// ParseGrubDefault returns the first top-level menuentry of cfg, which must
// have a set default="0" line and may set default only to that and to
// "${next_entry}". A submenu before it is an error; later ones are skipped,
// and so are blocks nested in the entry. A line that starts with } must be
// } alone. Words are split on spaces and tabs only, and a CR anywhere is an
// error. Cmdline is the text after the kernel path, with its ends trimmed;
// it must hold root=PARTUUID= with a value.
func ParseGrubDefault(cfg []byte) (GrubEntry, error) {
	var defaultZero, inEntry, done bool
	var depth int
	var linux, initrd [][]string
	var e GrubEntry
	if bytes.IndexByte(cfg, '\r') >= 0 {
		return GrubEntry{}, errors.New("grub.cfg has a CR; the image's file has LF line ends only")
	}
	for l := range bytes.Lines(cfg) {
		line := strings.TrimSuffix(string(l), "\n")
		f := strings.FieldsFunc(line, isBlank)
		switch {
		case len(f) == 0:
			continue
		case f[0] == "set" && len(f) >= 2 && strings.HasPrefix(f[1], "default="):
			switch {
			case len(f) == 2 && f[1] == `default="0"`:
				defaultZero = true
			case len(f) == 2 && f[1] == `default="${next_entry}"`:
			default:
				return GrubEntry{}, fmt.Errorf("grub.cfg line %q sets another default than \"0\" or \"${next_entry}\"", line)
			}
		case f[0] == "}" && len(f) != 1:
			return GrubEntry{}, fmt.Errorf("grub.cfg line %q has more than } on it", line)
		case inEntry && depth == 1 && f[0] == "linux":
			linux = append(linux, f)
			if len(f) >= 2 {
				// The text after the keyword and the path.
				rest := strings.TrimLeftFunc(line, isBlank)[len(f[0]):]
				rest = strings.TrimLeftFunc(rest, isBlank)[len(f[1]):]
				e.Kernel, e.Cmdline = f[1], NormalizeCmdline(rest)
			}
		case inEntry && depth == 1 && f[0] == "initrd":
			initrd = append(initrd, f)
		}
		if f[len(f)-1] == "{" {
			if depth == 0 && !done && f[0] == "submenu" {
				return GrubEntry{}, errors.New("grub.cfg has a submenu before its first menuentry")
			}
			if depth == 0 && !done && f[0] == "menuentry" {
				inEntry = true
			}
			depth++
		} else if len(f) == 1 && f[0] == "}" {
			if depth--; depth == 0 && inEntry {
				inEntry, done = false, true
			}
		}
	}
	switch {
	case !defaultZero:
		return GrubEntry{}, errors.New(`grub.cfg has no set default="0" line`)
	case !done:
		return GrubEntry{}, errors.New("grub.cfg has no complete top-level menuentry")
	case len(linux) != 1 || len(linux[0]) < 2:
		return GrubEntry{}, fmt.Errorf("the first menuentry has %d linux lines, want one with a path", len(linux))
	case len(initrd) != 1 || len(initrd[0]) != 2:
		return GrubEntry{}, fmt.Errorf("the first menuentry has %d initrd lines, want one with one path", len(initrd))
	case !slices.ContainsFunc(strings.FieldsFunc(e.Cmdline, isBlank), func(a string) bool {
		v, ok := strings.CutPrefix(a, "root=PARTUUID=")
		return ok && v != ""
	}):
		return GrubEntry{}, fmt.Errorf("kernel command line %q has no root=PARTUUID= with a value", e.Cmdline)
	}
	e.Initrd = initrd[0][1]
	return e, nil
}

// Partition is a partition's first sector and length in 512 byte sectors.
type Partition struct {
	Start, Sectors int64
}

// ParseSfdiskJSON returns partition n of sfdisk -J output for an image
// with 512 byte sectors. The partition's node is the device and n, with or
// without a p between them, and the partition must end by the table's last
// usable sector.
func ParseSfdiskJSON(js []byte, n int) (Partition, error) {
	var d struct {
		Table struct {
			Device     string `json:"device"`
			LastLBA    *int64 `json:"lastlba"`
			SectorSize int    `json:"sectorsize"`
			Partitions []struct {
				Node  string `json:"node"`
				Start *int64 `json:"start"`
				Size  *int64 `json:"size"` // in sectors
			} `json:"partitions"`
		} `json:"partitiontable"`
	}
	if err := json.Unmarshal(js, &d); err != nil {
		return Partition{}, fmt.Errorf("sfdisk -J: %w", err)
	}
	t := d.Table
	if t.SectorSize != 512 {
		return Partition{}, fmt.Errorf("sfdisk -J: sector size %d, want 512", t.SectorSize)
	}
	num := strconv.Itoa(n)
	var found []Partition
	for _, p := range t.Partitions {
		if t.Device == "" || n <= 0 || (p.Node != t.Device+num && p.Node != t.Device+"p"+num) {
			continue
		}
		if p.Start == nil || p.Size == nil || *p.Start < 0 || *p.Size <= 0 {
			return Partition{}, fmt.Errorf("sfdisk -J: %s needs a start and a positive size", p.Node)
		}
		if t.LastLBA == nil || *p.Size-1 > *t.LastLBA-*p.Start {
			return Partition{}, fmt.Errorf("sfdisk -J: %s does not end by the last usable sector", p.Node)
		}
		found = append(found, Partition{*p.Start, *p.Size})
	}
	if len(found) != 1 {
		return Partition{}, fmt.Errorf("sfdisk -J: %d partitions numbered %d on %q, want 1", len(found), n, t.Device)
	}
	return found[0], nil
}
