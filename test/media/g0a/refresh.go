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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// AliveFile is podman's mark, in the engine tmpdir that every libpod
// instance of this user shares, that a podman call refreshed the locks
// since boot. BootIDFile names this boot. Variables for tests.
var (
	AliveFile  = fmt.Sprintf("/run/user/%d/libpod/tmp/alive", os.Getuid())
	BootIDFile = "/proc/sys/kernel/random/boot_id"
)

// checkRefreshed fails unless alive holds this boot's ID. The instances of
// a user share one lock segment, and after a boot only the first podman
// call, which finds no alive, refreshes: it registers the locks of its own
// instance's containers and then creates alive, which a later call fills
// with the boot ID (podman v5.4.2 libpod/runtime.go L541 to L557 and L823
// to L889, runtime_linux.go L48 to L67). Were the G0a instance first, the
// default instance would skip its refresh and the lock IDs of containers
// it kept across the boot could go to new ones.
func checkRefreshed() error {
	boot, err := os.ReadFile(BootIDFile)
	if err != nil {
		return err
	}
	const fix = "; run podman ps without --root first, so that the default instance refreshes"
	alive, err := os.ReadFile(AliveFile)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s is missing: no podman call has refreshed since boot%s", AliveFile, fix)
	}
	if err != nil {
		return err
	}
	if a, b := strings.TrimSpace(string(alive)), strings.TrimSpace(string(boot)); a != b {
		return fmt.Errorf("%s holds %q, not this boot's ID %s%s", AliveFile, a, b, fix)
	}
	return nil
}
