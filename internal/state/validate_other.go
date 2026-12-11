//go:build !linux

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

package state

import (
	"fmt"
	"io"
	"os/exec"

	bolt "go.etcd.io/bbolt"
)

// recheck has no O_DIRECT or CPU affinity off Linux: a mismatch stands.
func recheck(*bolt.Tx, [][]byte, []byte, []byte) (string, error) { return "", nil }

// startPinned starts cmd: there is no CPU affinity off Linux.
func startPinned(cmd *exec.Cmd, _ int) error { return cmd.Start() }

// archiveUnreadable is `state archive-unreadable`, which needs Linux.
func archiveUnreadable(_, stderr io.Writer) int {
	_, _ = fmt.Fprintln(stderr, "archive-unreadable runs on Linux only")
	return 2
}
