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

package g0b

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/netip"
	"strings"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// KamailioManifest is the file kubelet on cp reads the Kamailio static Pod
// from.
const KamailioManifest = "/etc/kubernetes/manifests/kamailio.json"

// kamailioStaging is on the manifest's file system, outside the directory
// kubelet reads.
const kamailioStaging = "/etc/kubernetes/dravoip-kamailio.json.new"

// onVM runs argv on host over ssh and returns its stdout and stderr.
func onVM(ctx context.Context, e lab.Exec, s lab.SSH, host netip.Addr, stdin []byte, argv ...string) ([]byte, []byte, error) {
	a, err := s.Argv(host, argv)
	if err != nil {
		return nil, nil, err
	}
	stdout, stderr, err := e(ctx, a, stdin)
	if err != nil {
		err = fmt.Errorf("%s on %v: %w: %s", strings.Join(argv, " "), host, err, strings.TrimSpace(string(stderr)))
	}
	return stdout, stderr, err
}

// InstallKamailio puts the Kamailio static Pod of run runID on cp. The
// manifest is written whole to a staging file and checked by its sha256
// before a rename puts it where kubelet reads, so kubelet never reads part
// of one.
func InstallKamailio(ctx context.Context, e lab.Exec, s lab.SSH, cp netip.Addr, runID string) error {
	m, err := KamailioStaticPod(runID)
	if err != nil {
		return err
	}
	if _, _, err := onVM(ctx, e, s, cp, m, "sudo", "-n", "sh", "-c", `umask 077 && cat > "$1"`, "sh", kamailioStaging); err != nil {
		return err
	}
	out, _, err := onVM(ctx, e, s, cp, nil, "sudo", "-n", "sha256sum", "--", kamailioStaging)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(m)
	if got, want := strings.Fields(string(out)), hex.EncodeToString(sum[:]); len(got) == 0 || got[0] != want {
		return fmt.Errorf("staged Kamailio manifest on cp has sha256 %q, want %s", out, want)
	}
	_, _, err = onVM(ctx, e, s, cp, nil, "sudo", "-n", "mv", "-f", "--", kamailioStaging, KamailioManifest)
	return err
}
