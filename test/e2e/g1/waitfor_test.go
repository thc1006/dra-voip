//go:build e2e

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

package g1

import (
	"testing"
	"testing/synctest"
	"time"
)

// TestWaitFor runs waitFor on a fake clock with a condition that turns
// true at a set time.
func TestWaitFor(t *testing.T) {
	const never = time.Hour
	for _, tc := range []struct {
		name        string
		at, d       time.Duration // when the condition turns true, and the bound
		ok          bool
		least, most time.Duration // of the time waitFor returns
		calls       int
	}{
		{name: "true at once", d: 30 * time.Second, ok: true, calls: 1},
		{name: "a watch's first lines", at: 100 * time.Millisecond, d: 30 * time.Second, ok: true,
			least: 100 * time.Millisecond, most: 500 * time.Millisecond, calls: 2},
		{name: "true after 3.1 s", at: 3100 * time.Millisecond, d: 120 * time.Second, ok: true,
			least: 3100 * time.Millisecond, most: 3600 * time.Millisecond, calls: 8},
		{name: "true after 10 s", at: 10 * time.Second, d: 120 * time.Second, ok: true,
			least: 10 * time.Second, most: 11250 * time.Millisecond, calls: 17},
		{name: "true after 40 s", at: 40 * time.Second, d: 300 * time.Second, ok: true,
			least: 40 * time.Second, most: 42 * time.Second, calls: 33},
		{name: "never true in 30 s", at: never, d: 30 * time.Second,
			least: 30 * time.Second, most: 32 * time.Second, calls: 28},
		{name: "never true in 300 s", at: never, d: 300 * time.Second,
			least: 300 * time.Second, most: 302 * time.Second, calls: 163},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start, calls := time.Now(), 0
				took, ok := waitFor(tc.d, func() bool { calls++; return time.Since(start) >= tc.at })
				if ok != tc.ok || took < tc.least || took > tc.most || calls != tc.calls {
					t.Errorf("waitFor(%v) = %v, %v after %d calls, want %v to %v, %v after %d calls",
						tc.d, took, ok, calls, tc.least, tc.most, tc.ok, tc.calls)
				}
			})
		})
	}
}
