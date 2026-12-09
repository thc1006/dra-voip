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

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/test/media/topology"
)

const bootID = "3f6c2a9e-7d41-4b8a-9c05-1e2d3b4a5c6d\n"

// useBoot points the refresh check at a boot ID file and an alive file
// with content alive, or none when alive is nil. With bootID, podman counts
// as refreshed whatever the host's alive file holds.
func useBoot(t *testing.T, alive []byte) {
	t.Helper()
	dir := t.TempDir()
	oldAlive, oldBoot := AliveFile, BootIDFile
	AliveFile, BootIDFile = filepath.Join(dir, "alive"), filepath.Join(dir, "boot_id")
	t.Cleanup(func() { AliveFile, BootIDFile = oldAlive, oldBoot })
	if err := os.WriteFile(BootIDFile, []byte(bootID), 0o644); err != nil {
		t.Fatal(err)
	}
	if alive != nil {
		if err := os.WriteFile(AliveFile, alive, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCheckCleanNotRefreshed(t *testing.T) {
	for name, alive := range map[string][]byte{
		"no alive":       nil,
		"empty alive":    {},
		"another boot":   []byte("0d7c35a1-1d1e-4b3a-9f43-2b1b36a3c5e0\n"),
		"boot ID prefix": []byte("3f6c2a9e\n"),
	} {
		t.Run(name, func(t *testing.T) {
			useBoot(t, alive)
			f := cleanHost(t)
			wantErr(t, CheckClean(t.Context(), inInstance(t, f.runtime()), topology.G0a(), m01, runContainers, false), AliveFile, "podman ps")
			if calls := f.calls(); len(calls) > 0 {
				t.Errorf("podman called before the refresh check: %q", calls)
			}
		})
	}
}

func TestCheckCleanRefreshed(t *testing.T) {
	useBoot(t, []byte(bootID))
	if err := CheckClean(t.Context(), inInstance(t, cleanHost(t).runtime()), topology.G0a(), m01, runContainers, false); err != nil {
		t.Error(err)
	}
	// The default instance refreshes for itself; nothing to check.
	useBoot(t, nil)
	if err := checkClean(t, cleanHost(t)); err != nil {
		t.Error(err)
	}
}

func TestMissingImageInstance(t *testing.T) {
	useBoot(t, []byte(bootID))
	for name, ref := range map[string]string{"rtpengine": RTPengineImage, "pjsua": PjsuaImage} {
		f := cleanHost(t).on("image exists "+ref, fixed("", exit(1)))
		wantErr(t, CheckClean(t.Context(), inInstance(t, f.runtime()), topology.G0a(), m01, runContainers, false),
			"hack/build-images.sh "+name+", then podman save "+ref+" | "+g0aPodman+"load")
	}
}
