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
	"crypto/sha512"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestBaseImagePin(t *testing.T) {
	if !strings.HasSuffix(BaseImageURL, "/"+BaseImageName) || !strings.HasPrefix(BaseImageURL, "https://") {
		t.Errorf("URL %s, name %s", BaseImageURL, BaseImageName)
	}
	if !regexp.MustCompile(`^[0-9a-f]{128}$`).MatchString(BaseImageSHA512) {
		t.Errorf("SHA512 %q is not 128 lowercase hex digits", BaseImageSHA512)
	}
}

func TestFileSHA512(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	data := []byte("lab base image\n")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha512.Sum512(data)
	if got, err := FileSHA512(p); err != nil || got != hex.EncodeToString(sum[:]) {
		t.Errorf("FileSHA512 = %q, %v; want %x", got, err, sum)
	}
	if _, err := FileSHA512(p + "-missing"); err == nil {
		t.Error("FileSHA512 of a missing file did not fail")
	}
}

func TestNormalizeCmdline(t *testing.T) {
	for in, want := range map[string]string{
		"root=PARTUUID=x ro console=ttyS0\n": "root=PARTUUID=x ro console=ttyS0",
		" \t root=x  ro\tquiet \t\n\n":       "root=x  ro\tquiet",
		"root=x":                             "root=x",
		" \n\t":                              "",
	} {
		if got := NormalizeCmdline(in); got != want {
			t.Errorf("NormalizeCmdline(%q) = %q, want %q", in, got, want)
		}
	}
}

// grubCfg follows the structure of the image's grub.cfg: two set default
// lines, a menuentry whose linux line starts with a tab and ends in a space,
// then a submenu with two more entries.
const grubCfg = `### BEGIN /etc/grub.d/00_header ###
if [ "${next_entry}" ] ; then
   set default="${next_entry}"
   set next_entry=
else
   set default="0"
fi
function load_video {
  insmod all_video
}
menuentry 'Debian GNU/Linux' --class debian $menuentry_id_option 'gnulinux-simple-x' {
	load_video
	if [ x$grub_platform = xxen ]; then insmod xzio; insmod lzopio; fi
	search --no-floppy --fs-uuid --set=root x
	echo	'Loading Linux 6.12.118+deb13-cloud-amd64 ...'
	linux	/boot/vmlinuz-6.12.118+deb13-cloud-amd64 root=PARTUUID=1593293c-a732-44cd-acdb-651f97532215 ro console=tty0 console=ttyS0,115200 earlyprintk=ttyS0,115200 consoleblank=0 
	echo	'Loading initial ramdisk ...'
	initrd	/boot/initrd.img-6.12.118+deb13-cloud-amd64
}
submenu 'Advanced options for Debian GNU/Linux' $menuentry_id_option 'gnulinux-advanced-x' {
	menuentry 'Debian GNU/Linux, with Linux other' $menuentry_id_option 'gnulinux-other' {
		linux	/boot/vmlinuz-other root=PARTUUID=y ro
		initrd	/boot/initrd.img-other
	}
	menuentry 'Debian GNU/Linux, with Linux other (recovery mode)' {
		linux	/boot/vmlinuz-other root=PARTUUID=y ro single
		initrd	/boot/initrd.img-other
	}
}
`

func TestParseGrubDefault(t *testing.T) {
	const kernel = "/boot/vmlinuz-6.12.118+deb13-cloud-amd64"
	cmdline := "root=PARTUUID=1593293c-a732-44cd-acdb-651f97532215 ro console=tty0 console=ttyS0,115200 earlyprintk=ttyS0,115200 consoleblank=0"
	for cfg, want := range map[string]GrubEntry{
		grubCfg: {kernel, "/boot/initrd.img-6.12.118+deb13-cloud-amd64", cmdline},
		strings.Replace(grubCfg, " ro console=tty0", " ro  console=tty0", 1): {
			kernel, "/boot/initrd.img-6.12.118+deb13-cloud-amd64", strings.Replace(cmdline, "ro ", "ro  ", 1)},
		strings.Replace(grubCfg, "\tlinux\t"+kernel, "\tlinux\tx", 1): {"x", "/boot/initrd.img-6.12.118+deb13-cloud-amd64", cmdline},
		// A block nested in the entry, before its initrd line, and another
		// top-level entry after the submenu are not the default entry.
		strings.Replace(grubCfg, "\techo\t'Loading initial", "\tmenuentry 'nested' {\n\t\tlinux\t/boot/vmlinuz-nested root=PARTUUID=z\n\t}\n\techo\t'Loading initial", 1) +
			"menuentry 'Other' {\n\tlinux\t/boot/vmlinuz-later root=PARTUUID=w\n\tinitrd\t/boot/initrd.img-later\n}\n": {
			kernel, "/boot/initrd.img-6.12.118+deb13-cloud-amd64", cmdline},
	} {
		if got, err := ParseGrubDefault([]byte(cfg)); err != nil || got != want {
			t.Errorf("ParseGrubDefault = %+v, %v; want %+v", got, err, want)
		}
	}
}

func TestParseGrubDefaultRejects(t *testing.T) {
	linux := "\tlinux\t/boot/vmlinuz-6.12.118+deb13-cloud-amd64 root=PARTUUID="
	top := grubCfg[:strings.Index(grubCfg, "submenu")]
	entry, sub := strings.Index(grubCfg, "menuentry 'Debian GNU/Linux' --class"), strings.Index(grubCfg, "submenu")
	for name, cfg := range map[string]string{
		"only next_entry":      strings.Replace(grubCfg, `set default="0"`, "", 1),
		"no menuentry":         strings.Replace(top, "menuentry 'Debian GNU/Linux' --class", "if true; then # --class", 1),
		"no linux":             strings.Replace(grubCfg, linux, "\t# ", 1),
		"two linux":            strings.Replace(grubCfg, linux, linux+"x ro\n"+linux, 1),
		"no PARTUUID":          strings.Replace(grubCfg, "root=PARTUUID=1593", "root=UUID=1593", 1),
		"empty PARTUUID":       strings.Replace(grubCfg, "root=PARTUUID=1593293c-a732-44cd-acdb-651f97532215", "root=PARTUUID=", 1),
		"NBSP after linux":     strings.Replace(grubCfg, "\tlinux\t/boot/vmlinuz", "\tlinux\u00a0/boot/vmlinuz", 1),
		"no initrd":            strings.Replace(grubCfg, "\tinitrd\t/boot/initrd.img-6", "\t# /boot/initrd.img-6", 1),
		"unterminated":         top[:strings.LastIndex(top, "}")],
		"bare linux":           strings.Replace(grubCfg, linux, "\tlinux\n\t# ", 1),
		"submenu first":        grubCfg[:entry] + grubCfg[sub:] + grubCfg[entry:sub],
		"two initrd":           strings.Replace(grubCfg, "initrd.img-6.12.118+deb13-cloud-amd64", "initrd.img-6.12.118+deb13-cloud-amd64 /boot/x", 1),
		"default 0 and a word": strings.Replace(grubCfg, `set default="0"`, `set default="0" x`, 1),
		"default 1 later":      strings.Replace(grubCfg, `set default="0"`, `set default="0"`+"\n   set default=\"1\"", 1),
		"default unquoted":     strings.Replace(grubCfg, `set default="0"`, `set default=0`, 1),
		"} else {":             strings.Replace(grubCfg, "\tload_video\n", "\tload_video\n\tif true; then\n\t} else {\n", 1),
		"} and a word":         strings.Replace(grubCfg, "consoleblank=0 \n", "consoleblank=0 \n\t{\n\t} x\n\t}\n", 1),
		"entry ends in } x":    strings.Replace(grubCfg, "initrd.img-6.12.118+deb13-cloud-amd64\n}\n", "initrd.img-6.12.118+deb13-cloud-amd64\n} x\n", 1),
	} {
		if e, err := ParseGrubDefault([]byte(cfg)); err == nil {
			t.Errorf("%s: got %+v", name, e)
		}
	}
	if _, err := ParseGrubDefault([]byte(strings.Replace(grubCfg, linux, "\tlinux\n\t# ", 1))); err == nil || !strings.Contains(err.Error(), "linux lines") {
		t.Errorf("a linux line without a path: %v, want an error about the linux lines", err)
	}
	crlf := strings.ReplaceAll(grubCfg, "\n", "\r\n")
	if e, err := ParseGrubDefault([]byte(crlf)); err == nil || !strings.Contains(err.Error(), "CR") {
		t.Errorf("CRLF grub.cfg: got %+v, %v; want an error about CR", e, err)
	}
}

// sfdiskJSON is sfdisk -J output for a raw image whose partition 1 starts
// after 14 and 15, as in Debian cloud images.
const sfdiskJSON = `{
   "partitiontable": {
      "label": "gpt",
      "device": "/w/base.raw",
      "unit": "sectors",
      "firstlba": 2048,
      "lastlba": 6291422,
      "sectorsize": 512,
      "partitions": [
         {"node": "/w/base.raw1", "start": 262144, "size": 6027231, "type": "x", "name": ""},
         {"node": "/w/base.raw14", "start": 2048, "size": 6144, "type": "x"},
         {"node": "/w/base.raw15", "start": 8192, "size": 253952, "type": "x"}
      ]
   }
}`

func TestParseSfdiskJSON(t *testing.T) {
	for n, want := range map[int]Partition{1: {262144, 6027231}, 14: {2048, 6144}, 15: {8192, 253952}} {
		if got, err := ParseSfdiskJSON([]byte(sfdiskJSON), n); err != nil || got != want {
			t.Errorf("partition %d = %+v, %v; want %+v", n, got, err, want)
		}
	}
	// Partition 1 may end on the last usable sector.
	last := strings.Replace(sfdiskJSON, `"size": 6027231`, `"size": 6029279`, 1)
	if got, err := ParseSfdiskJSON([]byte(last), 1); err != nil || got != (Partition{262144, 6029279}) {
		t.Errorf("partition 1 up to lastlba = %+v, %v", got, err)
	}
	loop := strings.NewReplacer(`/w/base.raw"`, `/dev/loop0"`, "/w/base.raw", "/dev/loop0p").Replace(sfdiskJSON)
	for n, want := range map[int]Partition{1: {262144, 6027231}, 14: {2048, 6144}, 15: {8192, 253952}} {
		if got, err := ParseSfdiskJSON([]byte(loop), n); err != nil || got != want {
			t.Errorf("partition %d of a loop device = %+v, %v; want %+v", n, got, err, want)
		}
	}
	for name, js := range map[string]string{
		"sector size 4096": strings.Replace(sfdiskJSON, `"sectorsize": 512`, `"sectorsize": 4096`, 1),
		"no sector size":   strings.Replace(sfdiskJSON, `"sectorsize": 512,`, "", 1),
		"no partition 1":   strings.Replace(sfdiskJSON, `base.raw1"`, `base.raw2"`, 1),
		"no size":          strings.Replace(sfdiskJSON, `"size": 6027231,`, "", 1),
		"no start":         strings.Replace(sfdiskJSON, `"start": 262144,`, "", 1),
		"zero size":        strings.Replace(sfdiskJSON, `"size": 6027231`, `"size": 0`, 1),
		"two partition 1":  strings.Replace(sfdiskJSON, `base.raw14"`, `base.raw1"`, 1),
		"negative start":   strings.Replace(sfdiskJSON, `"start": 262144`, `"start": -1`, 1),
		"no device":        strings.NewReplacer(`"device": "/w/base.raw"`, `"device": ""`, `"node": "/w/base.raw1"`, `"node": "1"`).Replace(sfdiskJSON),
		"past lastlba":     strings.Replace(sfdiskJSON, `"size": 6027231`, `"size": 6029280`, 1),
		"no lastlba":       strings.Replace(sfdiskJSON, `"lastlba": 6291422,`, "", 1),
		"not JSON":         sfdiskJSON[1:],
	} {
		if p, err := ParseSfdiskJSON([]byte(js), 1); err == nil {
			t.Errorf("%s: got %+v", name, p)
		}
	}
}

func TestExtractSteps(t *testing.T) {
	const base, w = "/img/base.qcow2", "/w/work"
	e := GrubEntry{Kernel: "/boot/vmlinuz-6.12.118+deb13-cloud-amd64", Initrd: "/boot/initrd.img-6.12.118+deb13-cloud-amd64", Cmdline: "root=PARTUUID=x"}
	var got []ExtractStep
	for _, f := range []func() ([]ExtractStep, error){
		func() ([]ExtractStep, error) { return ImageSteps(base, w) },
		func() ([]ExtractStep, error) { return PartitionSteps(w, Partition{262144, 6027231}) },
		func() ([]ExtractStep, error) { return DumpSteps(w, e) },
	} {
		s, err := f()
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, s...)
	}
	want := []ExtractStep{
		{[]string{"qemu-img", "convert", "-f", "qcow2", "-O", "raw", base, w + "/base.raw"}, "", w + "/base.raw"},
		{[]string{"/usr/sbin/sfdisk", "-J", w + "/base.raw"}, w + "/sfdisk.json", w + "/sfdisk.json"},
		{[]string{"dd", "if=" + w + "/base.raw", "of=" + w + "/p1.img", "bs=512", "skip=262144", "count=6027231", "conv=sparse", "status=none"}, "", w + "/p1.img"},
		{[]string{"/usr/sbin/debugfs", "-R", "cat /boot/grub/grub.cfg", w + "/p1.img"}, w + "/grub.cfg", w + "/grub.cfg"},
		{[]string{"/usr/sbin/debugfs", "-R", "dump " + e.Kernel + " " + w + "/vmlinuz", w + "/p1.img"}, "", w + "/vmlinuz"},
		{[]string{"/usr/sbin/debugfs", "-R", "dump " + e.Initrd + " " + w + "/initrd.img", w + "/p1.img"}, "", w + "/initrd.img"},
	}
	if !slices.EqualFunc(got, want, func(a, b ExtractStep) bool {
		return slices.Equal(a.Argv, b.Argv) && a.Out == b.Out && a.Check == b.Check
	}) {
		t.Errorf("steps:\n%q\nwant\n%q", got, want)
	}

	for name, f := range map[string]func() ([]ExtractStep, error){
		"relative base":  func() ([]ExtractStep, error) { return ImageSteps("base.qcow2", w) },
		"relative work":  func() ([]ExtractStep, error) { return ImageSteps(base, "work") },
		"zero sectors":   func() ([]ExtractStep, error) { return PartitionSteps(w, Partition{262144, 0}) },
		"negative start": func() ([]ExtractStep, error) { return PartitionSteps(w, Partition{-1, 10}) },
		"space in work":  func() ([]ExtractStep, error) { return PartitionSteps("/w/my work", Partition{1, 10}) },
		"space in kernel": func() ([]ExtractStep, error) {
			return DumpSteps(w, GrubEntry{Kernel: "/boot/vm linuz", Initrd: e.Initrd})
		},
		"tab in initrd": func() ([]ExtractStep, error) {
			return DumpSteps(w, GrubEntry{Kernel: e.Kernel, Initrd: "/boot/i\tnitrd"})
		},
		"relative kernel":  func() ([]ExtractStep, error) { return DumpSteps(w, GrubEntry{Kernel: "vmlinuz", Initrd: e.Initrd}) },
		"quote in initrd":  func() ([]ExtractStep, error) { return DumpSteps(w, GrubEntry{Kernel: e.Kernel, Initrd: `/boot/"x`}) },
		"space in dump to": func() ([]ExtractStep, error) { return DumpSteps("/w/my work", e) },
		"unclean work":     func() ([]ExtractStep, error) { return ImageSteps(base, "/w/../etc") },
		"root as work":     func() ([]ExtractStep, error) { return PartitionSteps("/", Partition{1, 10}) },
		"unclean base":     func() ([]ExtractStep, error) { return ImageSteps("/img/./base.qcow2", w) },
		"work with /":      func() ([]ExtractStep, error) { return PartitionSteps("/w/work/", Partition{1, 10}) },
		"unclean kernel": func() ([]ExtractStep, error) {
			return DumpSteps(w, GrubEntry{Kernel: "/boot//vmlinuz", Initrd: e.Initrd})
		},
		"both relative": func() ([]ExtractStep, error) { return ImageSteps("b", "w") },
		"accent in kernel": func() ([]ExtractStep, error) {
			return DumpSteps(w, GrubEntry{Kernel: "/boot/vmlinuz-caf\u00e9", Initrd: e.Initrd})
		},
		"backslash": func() ([]ExtractStep, error) { return DumpSteps(w, GrubEntry{Kernel: e.Kernel, Initrd: `/boot/a\b`}) },
	} {
		if s, err := f(); err == nil {
			t.Errorf("%s: got %q", name, s)
		} else if strings.Contains(err.Error(), "\n") {
			t.Errorf("%s: error has more than one line: %q", name, err)
		}
	}
}
