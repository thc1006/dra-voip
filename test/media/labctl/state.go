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

// Package labctl builds and tears down the lab on the lab host. It runs
// every outside command through a lab.Exec.
package labctl

import (
	"os"
	"path/filepath"
)

// writeData writes a file; tests replace it to fail a write.
var writeData = (*os.File).Write

// writeFile replaces path so that a crash or a full disk leaves the old
// file or the new one, never part of it.
func writeFile(path string, data []byte) error { return place(path, data, os.Rename) }

// createFile is writeFile for a path that must not exist.
func createFile(path string, data []byte) error { return place(path, data, os.Link) }

func place(path string, data []byte, move func(oldpath, newpath string) error) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	_, err = writeData(f, data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = move(f.Name(), path)
	}
	_ = os.Remove(f.Name()) // gone after a rename
	if err == nil {
		err = syncDir(dir)
	}
	return err
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}
