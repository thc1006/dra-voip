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

package clock_test

import (
	"testing"
	"time"
)

// threadCPU skips the test: only Linux gives the CPU time of one thread
// through the syscall package.
func threadCPU(t *testing.T) time.Duration {
	t.Helper()
	t.Skip("needs the CPU time of a thread, read with getrusage(RUSAGE_THREAD) on Linux only")
	return 0
}
