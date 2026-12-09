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
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
)

// Boot is the direct kernel boot of a libvirt domain. Lab VMs boot this way,
// not through the GRUB in their image, so files on the lab host decide the
// kernel.
type Boot struct {
	Kernel  string `json:"kernel"`
	Initrd  string `json:"initrd"`
	Cmdline string `json:"cmdline"`
}

// textElem is an element read for its text alone.
type textElem struct{ Text string }

// UnmarshalXML refuses an element, comment or processing instruction in
// e, which encoding/xml would drop from the text.
func (e *textElem) UnmarshalXML(d *xml.Decoder, _ xml.StartElement) error {
	for {
		tok, err := d.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.CharData:
			e.Text += string(t)
		case xml.EndElement:
			return nil
		default:
			return errors.New("an element, comment or processing instruction inside <kernel>, <initrd> or <cmdline>")
		}
	}
}

// ParseDomainBoot reads the <os> boot elements of virsh dumpxml output. A
// domain without <kernel>, such as one that boots from disk, is an error,
// and so is anything ambiguous: a second <os>, <kernel>, <initrd> or
// <cmdline>, an element, comment or processing instruction inside one of
// the last three, or text or an element outside <domain>.
func ParseDomainBoot(data []byte) (Boot, error) {
	var d struct {
		XMLName xml.Name `xml:"domain"`
		OS      []struct {
			Kernel  []textElem `xml:"kernel"`
			Initrd  []textElem `xml:"initrd"`
			Cmdline []textElem `xml:"cmdline"`
		} `xml:"os"`
	}
	if err := decodeRoot(data, &d); err != nil {
		return Boot{}, fmt.Errorf("domain XML: %w", err)
	}
	if len(d.OS) != 1 {
		return Boot{}, fmt.Errorf("domain XML has %d <os> elements, want 1", len(d.OS))
	}
	o := d.OS[0]
	if len(o.Kernel) != 1 || o.Kernel[0].Text == "" {
		return Boot{}, errors.New("domain XML needs one <os><kernel>; without it the domain does not boot a host kernel file")
	}
	if len(o.Initrd) > 1 || len(o.Cmdline) > 1 {
		return Boot{}, errors.New("domain XML has more than one <initrd> or <cmdline>")
	}
	b := Boot{Kernel: o.Kernel[0].Text}
	if len(o.Initrd) == 1 {
		b.Initrd = o.Initrd[0].Text
	}
	if len(o.Cmdline) == 1 {
		b.Cmdline = o.Cmdline[0].Text
	}
	return b, nil
}

// BootRecord is what a run checks for one VM against the lab's baseline.
// The hashes identify the files on the host. Release and ProcCmdline, read
// inside the VM (uname -r, /proc/cmdline without its final newline), are
// only what the running kernel reports. The lab is trusted: if a file
// changes between QEMU's read and the hash, the check can pass although
// QEMU read other bytes.
type BootRecord struct {
	VM string `json:"vm"`
	Boot
	KernelSHA256 string `json:"kernelSHA256"`
	InitrdSHA256 string `json:"initrdSHA256"`
	Release      string `json:"release"`
	ProcCmdline  string `json:"procCmdline"`
}

// CheckBoot returns one line per field that differs between the baseline
// and got, byte for byte.
func CheckBoot(base, got BootRecord) []string {
	var diffs []string
	for _, f := range []struct{ name, base, got string }{
		{"vm", base.VM, got.VM},
		{"kernelPath", base.Kernel, got.Kernel},
		{"initrdPath", base.Initrd, got.Initrd},
		{"cmdline", base.Cmdline, got.Cmdline},
		{"kernelSHA256", base.KernelSHA256, got.KernelSHA256},
		{"initrdSHA256", base.InitrdSHA256, got.InitrdSHA256},
		{"release", base.Release, got.Release},
		{"procCmdline", base.ProcCmdline, got.ProcCmdline},
	} {
		if f.base != f.got {
			diffs = append(diffs, fmt.Sprintf("%s: baseline %q, got %q", f.name, f.base, f.got))
		}
	}
	return diffs
}

// FileSHA256 returns the hex SHA-256 of the file at path.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }() // read-only
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
