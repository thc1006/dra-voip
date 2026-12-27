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

package journal

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// fallocate and fdatasync are the system calls; tests swap them.
var fallocate, fdatasync = unix.Fallocate, unix.Fdatasync

// allocate gives f size bytes on disk, so that a record never waits for space.
func allocate(f *os.File, size int64) error {
	return uninterrupted(func() error { return fallocate(int(f.Fd()), 0, 0, size) })
}

// syncData is fdatasync: the size is fixed, so the data is what must reach the disk.
func syncData(f *os.File) error {
	return uninterrupted(func() error { return fdatasync(int(f.Fd())) })
}

// uninterrupted calls again while a signal, such as Go's preemption signal,
// interrupts the call, as os does for its own calls.
func uninterrupted(call func() error) error {
	for {
		if err := call(); !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}
