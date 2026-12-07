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

	"github.com/thc1006/dra-voip/test/media/lab"
)

// baseImageSHA512 is the pinned SHA-512 of the base image; tests replace
// it.
var baseImageSHA512 = lab.BaseImageSHA512

func (u *upRun) work() string { return filepath.Join(u.a.dir(), "work") }

// baseImage returns the base image to build from: UpOptions.BaseImage, or the
// cached copy, downloaded first if it is not there. Either way its SHA-512
// must be the pinned one.
func (u *upRun) baseImage(ctx context.Context) (string, error) {
	p := u.o.BaseImage
	if p == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, ".cache", "dra-voip-lab", lab.BaseImageName)
		if _, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) {
			if err := u.download(ctx, lab.BaseImageURL, p); err != nil {
				return "", err
			}
		}
	}
	got, err := lab.FileSHA512(p)
	if err != nil {
		return "", fmt.Errorf("base image: %w; without UpOptions.BaseImage the cached copy in ~/.cache/dra-voip-lab is used", err)
	}
	if got != baseImageSHA512 {
		return "", fmt.Errorf("base image %s has SHA-512 %s, not the pinned %s", p, got, baseImageSHA512)
	}
	u.rec.BaseImage.Name, u.rec.BaseImage.SHA512 = path.Base(p), got
	return p, nil
}

// download fetches url to dst through a temporary file, which becomes dst
// only if its SHA-512 is the pinned one.
func (u *upRun) download(ctx context.Context, url, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	tmp := dst + ".download"
	if _, _, err := u.e.Exec(ctx, []string{"curl", "-fL", "--retry", "3", "-sS", "-o", tmp, url}, nil); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("downloading %s: %w", url, err)
	}
	got, err := lab.FileSHA512(tmp)
	if err == nil && got != baseImageSHA512 {
		err = fmt.Errorf("%s has SHA-512 %s, not the pinned %s", url, got, baseImageSHA512)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

// bootFiles checks the base image the boot files come from.
func bootFiles(ctx context.Context, u *upRun) error {
	base, err := u.baseImage(ctx)
	if err != nil {
		return err
	}
	_ = base
	return os.MkdirAll(u.work(), 0o700)
}
