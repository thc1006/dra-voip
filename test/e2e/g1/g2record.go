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
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// NoteG2 adds to r the record of the G2 path that lib.sh's g2_record
// left in dir/record/g2, and the images that the Kamailio Pod in pods, an
// API snapshot, ran. The record does not hold when it is missing, when
// Kamailio's g2.cfg is not the stage's, or when it logs no G2-FORBIDDEN
// line, without which the 403 replies cannot be counted.
func (r *VariantRun) NoteG2(dir string, pods []byte) error {
	rec := filepath.Join(dir, "record", "g2")
	cfg, err := os.ReadFile(filepath.Join(rec, "kamailio", "g2.cfg"))
	if err != nil {
		return err
	}
	stage, err := os.ReadFile(filepath.Join(rec, "stage-g2.cfg.sha256"))
	if err != nil {
		return err
	}
	ua, err := os.ReadFile(filepath.Join(rec, "kamailio", "ua.list"))
	if err != nil {
		return err
	}
	// The chart's block scalar drops the final newlines, and g2cfg_sha256
	// hashes the stage's file without them.
	sum := fmt.Sprintf("%x", sha256.Sum256(bytes.TrimRight(cfg, "\n")))
	if want := strings.TrimSpace(string(stage)); sum != want {
		return fmt.Errorf("the Kamailio Pod's g2.cfg has SHA-256 %s, the stage's %s", sum, want)
	}
	if !bytes.Contains(cfg, []byte("G2-FORBIDDEN")) {
		return errors.New("the Kamailio Pod's g2.cfg logs no G2-FORBIDDEN line")
	}
	p, err := kamailioPod(pods)
	if err != nil {
		return err
	}
	_, kamailio := podImage(p, "kamailio")
	ref, executor := podImage(p, "executor")
	if kamailio == "" || executor == "" {
		return fmt.Errorf("pod %s has no image ID of container kamailio or executor", p.Name)
	}
	r.Kamailio = &runjson.Kamailio{Image: kamailio, CfgSHA256: runjson.SHA256(sum)}
	r.G2 = &runjson.G2{WitnessSource: "kamailio", ExecutorImage: runjson.PodImage{Ref: ref, Digest: executor},
		UAListSHA256: runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256(ua)))}
	r.G2.GuardLines, r.G2.Replies403 = guardLines(rec, p)
	return nil
}

// guardLines counts g2.cfg's guard lines and 403 replies in the logs of
// p's kamailio container in rec: its current one and, after a restart,
// the one before. Both are absent when a log cannot be counted, or is
// gone after a second restart.
func guardLines(rec string, p corev1.Pod) (map[string]int64, *int64) {
	var restarts int32
	for _, s := range p.Status.ContainerStatuses {
		if s.Name == "kamailio" {
			restarts = s.RestartCount
		}
	}
	if restarts > 1 {
		return nil, nil
	}
	lines, forbidden := map[string]int64{}, int64(0)
	for _, name := range []string{"kamailio.log", "kamailio-previous.log"}[:restarts+1] {
		b, err := os.ReadFile(filepath.Join(rec, "logs", name))
		if err != nil {
			return nil, nil
		}
		l, n, err := runjson.GuardLines(string(b))
		if err != nil {
			return nil, nil
		}
		for k, v := range l {
			lines[k] += v
		}
		forbidden += n
	}
	return lines, &forbidden
}

// kamailioPod returns the one Kamailio Pod in snapshot, whose items may
// be of other kinds too.
func kamailioPod(snapshot []byte) (corev1.Pod, error) {
	var list struct{ Items []corev1.Pod }
	if err := json.Unmarshal(snapshot, &list); err != nil {
		return corev1.Pod{}, err
	}
	pods := slices.DeleteFunc(list.Items, func(p corev1.Pod) bool { return p.Labels["app.kubernetes.io/name"] != "kamailio" })
	if len(pods) != 1 {
		return corev1.Pod{}, fmt.Errorf("the snapshot has %d Kamailio Pods, want 1", len(pods))
	}
	return pods[0], nil
}

// podImage returns the image of container c in p's spec and the digest of
// the image it ran. kind loads images without a repo digest, and kubelet
// then gives the image ID alone.
func podImage(p corev1.Pod, c string) (string, runjson.ImageID) {
	var ref, id string
	if i := slices.IndexFunc(p.Spec.Containers, func(s corev1.Container) bool { return s.Name == c }); i >= 0 {
		ref = p.Spec.Containers[i].Image
	}
	if i := slices.IndexFunc(p.Status.ContainerStatuses, func(s corev1.ContainerStatus) bool { return s.Name == c }); i >= 0 {
		id = p.Status.ContainerStatuses[i].ImageID
	}
	if _, digest, ok := strings.Cut(id, "@"); ok {
		id = digest
	}
	return ref, runjson.ImageID(id)
}
