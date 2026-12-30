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
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/fault"
)

var randText = rand.Text

// CDITempPrefix starts uid's temporary CDI spec name, for scans after a crash.
func CDITempPrefix(uid string) string { return "dra.voip-claim-" + uid }

// WriteFile makes dir/final hold data. A final file that holds data
// already stays, and dir is synced; one that holds other bytes is
// recorded in rec and the log with both SHA-256. Otherwise it writes a
// temporary file named tmp, a random part and ".tmp" in dir itself, made
// with O_EXCL and O_NOFOLLOW, syncs it, renames it to final, syncs dir
// and reads final back, recording the last three steps in rec. Until the
// rename, an error removes the temporary file. It returns what it read of
// final.
func WriteFile(rec *events.Recorder, dir, final, tmp string, data []byte, mode os.FileMode) (got []byte, err error) {
	path := filepath.Join(dir, final)
	found, err := readNoFollow(path)
	switch {
	case err == nil && bytes.Equal(found, data):
		// An earlier call may have renamed it and failed before this sync.
		if err := syncDir(dir); err != nil {
			return nil, err
		}
		_ = rec.Record("dir-fsync", map[string]string{"dir": dir})
		_ = rec.Record("read-back", map[string]string{"path": path, "sha256": fmt.Sprintf("%x", sha256.Sum256(found))})
		return found, nil
	case err == nil:
		f, d := fmt.Sprintf("%x", sha256.Sum256(found)), fmt.Sprintf("%x", sha256.Sum256(data))
		_ = rec.Record("differs", map[string]string{"path": path, "found": f, "stored": d})
		slog.Warn("file differs from the stored bytes, writing them back", "path", path, "found", f, "stored", d)
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	name := filepath.Join(dir, tmp+"."+randText()+".tmp")
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, mode)
	if err != nil {
		return nil, err
	}
	defer func() {
		if name != "" {
			err = errors.Join(err, os.Remove(name))
		}
	}()
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode) // not the umask's
	}
	if err == nil {
		err = fsync(f)
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return nil, err
	}
	if err := fault.Point(fault.FilesAfterTmpFsync); err != nil {
		return nil, err
	}
	if err := os.Rename(name, path); err != nil {
		return nil, err
	}
	name = ""
	_ = rec.Record("rename", map[string]string{"path": path})
	if err := fault.Point(fault.FilesAfterRename); err != nil {
		return nil, err
	}
	if err := syncDir(dir); err != nil {
		return nil, err
	}
	_ = rec.Record("dir-fsync", map[string]string{"dir": dir})
	if err := fault.Point(fault.FilesAfterDirFsync); err != nil {
		return nil, err
	}
	got, err = readNoFollow(path)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(got, data) {
		return nil, fmt.Errorf("%s: read back differs from the bytes written", path)
	}
	_ = rec.Record("read-back", map[string]string{"path": path, "sha256": fmt.Sprintf("%x", sha256.Sum256(got))})
	return got, nil
}

// RemoveFile unlinks dir/name, if there, and syncs dir.
func RemoveFile(dir, name string) error {
	if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(dir)
}

// fsync is swapped in tests to see when a new file is synced.
var fsync = (*os.File).Sync

var syncDir = func(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func readNoFollow(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(f)
	return b, errors.Join(err, f.Close())
}
