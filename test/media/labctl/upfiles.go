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

package labctl

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// baseImageSHA512 is the pinned SHA-512 of the base image; tests replace
// it.
var baseImageSHA512 = lab.BaseImageSHA512

func (u *upRun) work() string { return filepath.Join(u.a.dir(), "work") }

// cacheFile is name in ~/.cache/dra-voip-lab, where up keeps the files it
// downloads.
func cacheFile(name string) (string, error) {
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".cache", "dra-voip-lab", name), err
}

// baseImage returns the base image to build from: UpOptions.BaseImage, or the
// cached copy, downloaded first if it is not there or its SHA-512 is not
// the pinned one. Either way its SHA-512 must be the pinned one.
func (u *upRun) baseImage(ctx context.Context) (string, error) {
	p := u.o.BaseImage
	cached := p == ""
	if cached {
		var err error
		if p, err = cacheFile(lab.BaseImageName); err != nil {
			return "", err
		}
	}
	got, err := lab.FileSHA512(p)
	if cached && (errors.Is(err, fs.ErrNotExist) || err == nil && got != baseImageSHA512) {
		// Missing, or its SHA-512 is not the pinned one: download it again.
		if err := download(ctx, u.e, lab.BaseImageURL, p, lab.FileSHA512, baseImageSHA512); err != nil {
			return "", err
		}
		got, err = baseImageSHA512, nil
	}
	if err != nil {
		return "", fmt.Errorf("base image: %w; without UpOptions.BaseImage the cached copy in ~/.cache/dra-voip-lab is used", err)
	}
	if got != baseImageSHA512 {
		return "", fmt.Errorf("base image %s has SHA-512 %s, not the pinned %s", p, got, baseImageSHA512)
	}
	u.rec.BaseImage.Name, u.rec.BaseImage.SHA512 = path.Base(p), got
	return p, nil
}

// curl downloads url to out. A connection that stalls fails: below 1 KiB/s
// for two minutes, or no connection in 30 seconds.
func curl(out, url string) []string {
	return []string{"curl", "-fL", "--retry", "3", "--retry-all-errors", "-sS", "--connect-timeout", "30", "--speed-limit", "1024", "--speed-time", "120", "-o", out, url}
}

// download fetches url to dst through dst.download, which becomes dst only
// if sum gives the pinned want. The file is synced before the rename and
// its directory after it, so a crash leaves no empty dst.
func download(ctx context.Context, e Env, url, dst string, sum func(string) (string, error), want string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	tmp := dst + ".download"
	// A curl left by a killed labctl may still write to it.
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_, _, err := e.Exec(ctx, curl(tmp, url), nil)
	var got string
	if err == nil {
		got, err = sum(tmp)
	}
	if err == nil && got != want {
		err = fmt.Errorf("it has %s, not the pinned %s", got, want)
	}
	var f *os.File
	if err == nil {
		f, err = os.Open(tmp)
	}
	if err == nil {
		err = errors.Join(fsync(f), f.Close())
	}
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("downloading %s: %w", url, err)
	}
	return syncDir(filepath.Dir(dst))
}

// runSteps runs extraction steps as the operator: stdout goes to Out,
// and Check must then be a file that is not empty.
func (u *upRun) runSteps(ctx context.Context, steps []lab.ExtractStep) error {
	for _, s := range steps {
		out, _, err := u.e.Exec(ctx, s.Argv, nil)
		if err != nil {
			return fmt.Errorf("%s: %w", strings.Join(s.Argv, " "), err)
		}
		if s.Out != "" {
			if err := os.WriteFile(s.Out, out, 0o600); err != nil {
				return err
			}
		}
		if fi, err := os.Stat(s.Check); err != nil || fi.Size() == 0 {
			return fmt.Errorf("%s left no %s: %v", strings.Join(s.Argv, " "), s.Check, err)
		}
	}
	return nil
}

// make runs a root command that creates r, with r recorded as intent
// before and as created after.
func (u *upRun) make(ctx context.Context, r Resource, argv ...string) error {
	if err := u.a.Intent(Resource{Kind: r.Kind, Name: r.Name}); err != nil {
		return err
	}
	if _, err := u.e.sudo(ctx, argv...); err != nil {
		return err
	}
	return u.a.Created(r)
}

// bootFiles takes the kernel, initrd and command line of the base image's
// default GRUB entry, without root, and installs the two files in
// lab.ImageDir/boot.
func bootFiles(ctx context.Context, u *upRun) error {
	base, err := u.baseImage(ctx)
	if err != nil {
		return err
	}
	u.base = base
	work := u.work()
	if err := os.MkdirAll(work, 0o700); err != nil {
		return err
	}
	steps, err := lab.ImageSteps(base, work)
	if err == nil {
		err = u.runSteps(ctx, steps)
	}
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(work, "sfdisk.json"))
	if err != nil {
		return err
	}
	p, err := lab.ParseSfdiskJSON(b, 1)
	if err == nil {
		steps, err = lab.PartitionSteps(work, p)
	}
	if err == nil {
		err = u.runSteps(ctx, steps)
	}
	if err != nil {
		return err
	}
	if b, err = os.ReadFile(filepath.Join(work, "grub.cfg")); err != nil {
		return err
	}
	g, err := lab.ParseGrubDefault(b)
	if err == nil {
		steps, err = lab.DumpSteps(work, g)
	}
	if err == nil {
		err = u.runSteps(ctx, steps)
	}
	if err != nil {
		return err
	}
	kernel, initrd := lab.ImageDir+"/boot/"+path.Base(g.Kernel), lab.ImageDir+"/boot/"+path.Base(g.Initrd)
	for _, d := range []string{lab.ImageDir, lab.ImageDir + "/boot"} {
		if err := u.make(ctx, Resource{Kind: KindDir, Name: d}, "install", "-d", "-m", "0711", d); err != nil {
			return err
		}
	}
	sums := map[string]string{}
	for src, dst := range map[string]string{"vmlinuz": kernel, "initrd.img": initrd} {
		sum, err := lab.FileSHA256(filepath.Join(work, src))
		if err != nil {
			return err
		}
		r := Resource{Kind: KindFile, Name: dst, Detail: map[string]string{"sha256": sum}}
		if err := u.make(ctx, r, "install", "-m", "0644", "-o", "root", "-g", "root", filepath.Join(work, src), dst); err != nil {
			return err
		}
		out, err := u.e.sudo(ctx, "sha256sum", "--", dst)
		if err != nil {
			return err
		}
		if got, err := sha256Of(out); err != nil || got != sum {
			return fmt.Errorf("%s has SHA-256 %q after install, not %s: %v", dst, got, sum, err)
		}
		sums[src] = sum
	}
	u.rec.Grub = g
	u.rec.Boot = lab.Boot{Kernel: kernel, Initrd: initrd, Cmdline: g.Cmdline}
	u.rec.KernelSHA256, u.rec.InitrdSHA256 = sums["vmlinuz"], sums["initrd.img"]
	for _, f := range []string{"base.raw", "p1.img"} {
		if err := os.Remove(filepath.Join(work, f)); err != nil {
			return err
		}
	}
	return nil
}

// checkSecret makes sure a root file that holds keys or certificates is
// 0600 as the operator sees it with Lstat.
func checkSecret(p string) error {
	fi, err := lstat(p)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		return fmt.Errorf("%s is %v after install, not a 0600 file", p, fi.Mode())
	}
	return nil
}

// disks makes each VM's disk from the base image as the operator, in the
// work directory, and installs it 0600 as root; qemu-img never runs as
// root.
func disks(ctx context.Context, u *upRun) error {
	// The same thresholds as prereq, on the file system of the state
	// directory, where the copies are made.
	free, err := freeSpace(u.e)
	if err != nil {
		return err
	}
	for _, m := range free {
		if why := checkMounts([]lab.MountFree{m}); slices.Contains(m.Roles, "state") && len(why) > 0 {
			return errors.New(strings.Join(why, "\n"))
		}
	}
	for _, vm := range u.e.Lab.VMs {
		w, dst := filepath.Join(u.work(), vm.Name+".qcow2"), lab.DiskPath(vm.Name)
		for _, argv := range [][]string{
			{"qemu-img", "convert", "-f", "qcow2", "-O", "qcow2", u.base, w},
			{"qemu-img", "resize", w, fmt.Sprintf("%dG", vm.DiskGiB)},
		} {
			if _, _, err := u.e.Exec(ctx, argv, nil); err != nil {
				return fmt.Errorf("%s: %w", strings.Join(argv, " "), err)
			}
		}
		if err := u.make(ctx, Resource{Kind: KindFile, Name: dst}, "install", "-m", "0600", "-o", "root", "-g", "root", w, dst); err != nil {
			return err
		}
		if err := os.Remove(w); err != nil {
			return err
		}
		if err := checkSecret(dst); err != nil {
			return err
		}
	}
	return nil
}
