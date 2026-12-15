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

// Package kind is the harness of the e2e cases that run on kind.
package kind

import "time"

// WaitFor calls ok until it returns true, for at most d, and returns how
// long that took. Between calls it sleeps an eighth of the time waited so
// far, at least 500 ms and at most 2 s.
func WaitFor(d time.Duration, ok func() bool) (time.Duration, bool) {
	start := time.Now()
	for !ok() {
		waited := time.Since(start)
		if waited > d {
			return waited, false
		}
		time.Sleep(min(max(waited/8, 500*time.Millisecond), 2*time.Second))
	}
	return time.Since(start), true
}
