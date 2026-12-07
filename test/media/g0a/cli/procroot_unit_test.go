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

package cli

import (
	"os"
	"path/filepath"

	"github.com/thc1006/dra-voip/test/media/g0a"
)

// The unit tests see no conmon of the host, even while a smoke run is up,
// see podman as refreshed since this boot, and run in the default
// instance whatever the shell exports; the smoke test, built with the g0a
// tag, scans the real /proc.
func init() {
	g0a.ProcRoot = filepath.Join("testdata", "no-proc")
	g0a.AliveFile = g0a.BootIDFile
	_ = os.Unsetenv("DRAVOIP_PODMAN_ROOT")
	_ = os.Unsetenv("DRAVOIP_PODMAN_RUNROOT")
}
