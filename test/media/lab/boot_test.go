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
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const directBootXML = `<domain type='kvm'>
  <name>example-vm</name>
  <os>
    <type arch='x86_64' machine='q35'>hvm</type>
    <kernel>/var/lib/libvirt/images/vmlinuz-6.12.118+deb13-cloud-amd64</kernel>
    <initrd>/var/lib/libvirt/images/initrd.img-6.12.118+deb13-cloud-amd64</initrd>
    <cmdline>root=PARTUUID=00000000-0000-0000-0000-000000000001 ro console=ttyS0</cmdline>
  </os>
</domain>`

func TestParseDomainBoot(t *testing.T) {
	got, err := ParseDomainBoot([]byte(directBootXML))
	if err != nil {
		t.Fatal(err)
	}
	want := Boot{
		Kernel:  "/var/lib/libvirt/images/vmlinuz-6.12.118+deb13-cloud-amd64",
		Initrd:  "/var/lib/libvirt/images/initrd.img-6.12.118+deb13-cloud-amd64",
		Cmdline: "root=PARTUUID=00000000-0000-0000-0000-000000000001 ro console=ttyS0",
	}
	if got != want {
		t.Errorf("ParseDomainBoot = %+v; want %+v", got, want)
	}
	if _, err := ParseDomainBoot([]byte(directBootXML + "\n<!-- dumped -->\n<?note dumped?>\n")); err != nil {
		t.Errorf("trailing comment and processing instruction: %v", err)
	}
	if _, err := ParseDomainBoot([]byte(`<?xml version="1.0"?>` + "\n<!-- dumped -->\n" + directBootXML)); err != nil {
		t.Errorf("leading declaration and comment: %v", err)
	}

	for name, doc := range map[string]string{
		"disk boot":       `<domain type='kvm'><os><type arch='x86_64' machine='q35'>hvm</type><boot dev='hd'/></os></domain>`,
		"not a domain":    `<network><os><kernel>/boot/vmlinuz</kernel></os></network>`,
		"malformed":       `<domain><os><kernel>/boot/vmlinuz</os>`,
		"trailing data":   `<domain><os><kernel>/k</kernel></os></domain><domain/>`,
		"two kernels":     `<domain><os><kernel>/k1</kernel><kernel>/k2</kernel></os></domain>`,
		"two os":          `<domain><os><kernel>/k1</kernel></os><os><type>hvm</type></os></domain>`,
		"two initrds":     `<domain><os><kernel>/k</kernel><initrd>/i1</initrd><initrd>/i2</initrd></os></domain>`,
		"two cmdlines":    `<domain><os><kernel>/k</kernel><cmdline>ro</cmdline><cmdline>rw</cmdline></os></domain>`,
		"trailing text":   `<domain><os><kernel>/k</kernel></os></domain>text`,
		"leading text":    `text<domain><os><kernel>/k</kernel></os></domain>`,
		"leading doctype": `<!DOCTYPE domain><domain><os><kernel>/k</kernel></os></domain>`,
		"empty kernel":    `<domain><os><kernel></kernel><initrd>/i</initrd></os></domain>`,
		"kernel child":    `<domain><os><kernel>/boot/a<x>/b</x>/c</kernel></os></domain>`,
		"initrd child":    `<domain><os><kernel>/k</kernel><initrd>/i<x/></initrd></os></domain>`,
		"cmdline child":   `<domain><os><kernel>/k</kernel><cmdline>ro <x>rw</x></cmdline></os></domain>`,
		"kernel comment":  `<domain><os><kernel>/boot/a<!--x-->/c</kernel></os></domain>`,
		"initrd pi":       `<domain><os><kernel>/k</kernel><initrd>/i<?x y?></initrd></os></domain>`,
		"cmdline comment": `<domain><os><kernel>/k</kernel><cmdline>ro<!-- rw --></cmdline></os></domain>`,
	} {
		if b, err := ParseDomainBoot([]byte(doc)); err == nil {
			t.Errorf("%s: ParseDomainBoot = %+v, nil; want an error", name, b)
		}
	}
}

func TestCheckBoot(t *testing.T) {
	base := BootRecord{
		VM: "ua-1",
		Boot: Boot{
			Kernel:  "/var/lib/libvirt/images/vmlinuz-6.12.118+deb13-cloud-amd64",
			Initrd:  "/var/lib/libvirt/images/initrd.img-6.12.118+deb13-cloud-amd64",
			Cmdline: "root=PARTUUID=00000000-0000-0000-0000-000000000001 ro console=ttyS0",
		},
		KernelSHA256: strings.Repeat("ab", 32),
		InitrdSHA256: strings.Repeat("cd", 32),
		Release:      "6.12.118+deb13-cloud-amd64",
		ProcCmdline:  "BOOT_IMAGE=/vmlinuz root=PARTUUID=00000000-0000-0000-0000-000000000001 ro console=ttyS0",
	}
	if d := CheckBoot(base, base); len(d) != 0 {
		t.Errorf("same records: %q; want none", d)
	}
	for _, tc := range []struct {
		field  string
		change func(*BootRecord)
	}{
		{"vm", func(r *BootRecord) { r.VM = "ua-2" }},
		{"kernelPath", func(r *BootRecord) { r.Kernel += "x" }},
		{"initrdPath", func(r *BootRecord) { r.Initrd = strings.Replace(r.Initrd, "118", "117", 1) }},
		{"cmdline", func(r *BootRecord) { r.Cmdline += " " }},
		{"cmdline", func(r *BootRecord) { r.Cmdline = strings.Replace(r.Cmdline, " ro", "  ro", 1) }},
		{"kernelSHA256", func(r *BootRecord) { r.KernelSHA256 = "bb" + r.KernelSHA256[2:] }},
		{"initrdSHA256", func(r *BootRecord) { r.InitrdSHA256 = r.InitrdSHA256[:63] + "e" }},
		{"release", func(r *BootRecord) { r.Release = "6.12.119+deb13-cloud-amd64" }},
		{"procCmdline", func(r *BootRecord) { r.ProcCmdline += "\n" }},
	} {
		got := base
		tc.change(&got)
		d := CheckBoot(base, got)
		if len(d) != 1 || !strings.HasPrefix(d[0], tc.field+": ") {
			t.Errorf("%s changed: %q; want one difference in %s", tc.field, d, tc.field)
		}
	}
}

func TestFileSHA256(t *testing.T) {
	data := []byte(strings.Repeat("kernel image ", 100000))
	path := filepath.Join(t.TempDir(), "vmlinuz")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	got, err := FileSHA256(path)
	if want := hex.EncodeToString(sum[:]); err != nil || got != want {
		t.Errorf("FileSHA256 = %q, %v; want %q", got, err, want)
	}
	if got, err := FileSHA256(path + ".missing"); err == nil {
		t.Errorf("missing file: %q, nil; want an error", got)
	}
}
