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
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// KamailioManifest is the file kubelet on cp reads the Kamailio static Pod
// from.
const KamailioManifest = "/etc/kubernetes/manifests/kamailio.json"

// kamailioStaging is on the manifest's file system, outside the directory
// kubelet reads.
const kamailioStaging = "/etc/kubernetes/dravoip-kamailio.json.new"

// kubectl runs kubectl on cp as the cluster admin.
var kubectl = []string{"sudo", "-n", "kubectl", "--kubeconfig", "/etc/kubernetes/admin.conf"}

// pollEvery spaces the reads of a wait; a variable for tests.
var pollEvery = time.Second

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

// mirrorPod is Kamailio's mirror Pod. Its own UID is the API server's;
// StaticUID, from the config.mirror annotation, is the static Pod's UID,
// which kubelet hashes from the manifest and labels the containers with.
type mirrorPod struct {
	StaticUID, RunID, ContainerID string
}

func parseMirrorPod(b []byte) (mirrorPod, error) {
	var p struct {
		Metadata struct{ Annotations map[string]string }
		Status   struct {
			ContainerStatuses []struct{ Name, ContainerID string }
		}
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return mirrorPod{}, err
	}
	m := mirrorPod{StaticUID: p.Metadata.Annotations["kubernetes.io/config.mirror"], RunID: p.Metadata.Annotations[RunKey]}
	if m.StaticUID == "" {
		return m, errors.New("kamailio-cp has no config.mirror annotation")
	}
	for _, c := range p.Status.ContainerStatuses {
		if c.Name == "kamailio" {
			m.ContainerID, _ = strings.CutPrefix(c.ContainerID, "containerd://")
		}
	}
	return m, nil
}

// WaitKamailio waits until Kamailio's mirror Pod is that of run runID, with
// a static Pod UID other than prevUID, and its container has logged
// G0-READY; it returns that UID. The log of an earlier run's container,
// which may still be listed, never counts.
func WaitKamailio(ctx context.Context, e lab.Exec, s lab.SSH, cp netip.Addr, runID, prevUID string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, timeout, fmt.Errorf("not within %v", timeout))
	defer cancel()
	var last error
	for {
		var m mirrorPod
		out, _, err := onVM(ctx, e, s, cp, nil, slices.Concat(kubectl, []string{"get", "pod", "kamailio-cp", "-n", "kube-system", "-o", "json"})...)
		if err == nil {
			m, err = parseMirrorPod(out)
		}
		switch {
		case err != nil:
		case m.RunID != runID || m.StaticUID == prevUID:
			err = fmt.Errorf("kamailio-cp is of run %q with static Pod UID %s", m.RunID, m.StaticUID)
		case m.ContainerID == "":
			err = fmt.Errorf("kamailio-cp (UID %s) has no container yet", m.StaticUID)
		default:
			var stdout, stderr []byte
			if stdout, stderr, err = onVM(ctx, e, s, cp, nil, "sudo", "-n", "crictl", "logs", m.ContainerID); err == nil {
				if strings.Contains(string(stdout)+string(stderr), "G0-READY") {
					return m.StaticUID, nil
				}
				err = fmt.Errorf("container %s of kamailio-cp (UID %s) has not logged G0-READY", m.ContainerID, m.StaticUID)
			}
		}
		last = err
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("kamailio for run %s: %w; last: %v", runID, context.Cause(ctx), last)
		case <-time.After(pollEvery):
		}
	}
}
