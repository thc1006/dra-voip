//go:build !g0a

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

package g0a

import "path/filepath"

// Unit tests see no real conmon, even while a smoke run is up; the smoke
// test, built with the g0a tag, scans the real /proc.
func init() {
	ProcRoot = filepath.Join("testdata", "no-proc")
}
