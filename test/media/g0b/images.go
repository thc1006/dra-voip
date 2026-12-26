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
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/containers"
)

// WantImage is an image the build loaded, with its digests.
type WantImage struct {
	Ref, ConfigDigest, RepoDigest string
}

// RunningImage is one container of a G0b Pod as it runs. PodImageID is the
// imageID the Pod publishes, kept to trace only: kubelet fills it from the
// CRI's image ref, a repo digest when the image has one. ImageID is the
// CRI's image_id, the config digest on the node. Waiting is why kubelet has
// not started the container, such as ErrImagePull.
type RunningImage struct {
	Pod, UID, RunID, Container, ContainerID, PodImageID, ImageID, ImageRef string
	RepoDigests                                                            []string
	Waiting                                                                string `json:",omitempty"`
}

// mirrorKey holds the static Pod's UID on a mirror Pod.
const mirrorKey = "kubernetes.io/config.mirror"

var configDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// PodContainers reads each container of a Pod from kubectl's JSON, its
// init containers first. UID is the UID the containers are labeled with:
// for a mirror Pod the static Pod's, otherwise the Pod's own.
func PodContainers(podJSON []byte) ([]RunningImage, error) {
	type status struct {
		Name, ContainerID, ImageID string
		State                      struct{ Waiting struct{ Reason string } }
	}
	var p struct {
		Metadata struct {
			Name, UID           string
			Labels, Annotations map[string]string
		}
		Spec struct {
			InitContainers, Containers []struct{ Name, Image string }
		}
		Status struct {
			InitContainerStatuses, ContainerStatuses []status
		}
	}
	if err := json.Unmarshal(podJSON, &p); err != nil {
		return nil, err
	}
	m := p.Metadata
	uid := cmp.Or(m.Annotations[mirrorKey], m.UID)
	if uid == "" {
		return nil, fmt.Errorf("pod %s has no UID", m.Name)
	}
	var out []RunningImage
	for _, c := range slices.Concat(p.Spec.InitContainers, p.Spec.Containers) {
		r := RunningImage{Pod: m.Name, UID: uid, RunID: cmp.Or(m.Labels[RunKey], m.Annotations[RunKey]), Container: c.Name, ImageRef: c.Image}
		for _, s := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
			if s.Name == c.Name {
				r.ContainerID, _ = strings.CutPrefix(s.ContainerID, "containerd://")
				r.PodImageID, r.Waiting = s.ImageID, s.State.Waiting.Reason
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// CRIContainer reads crictl inspect -o json: the container's ID, the Pod UID
// and container name it is labeled with, and its image_id.
func CRIContainer(inspectJSON []byte) (RunningImage, error) {
	var c struct {
		Status struct {
			ID      string
			Labels  map[string]string
			ImageID string `json:"imageId"`
		}
	}
	if err := json.Unmarshal(inspectJSON, &c); err != nil {
		return RunningImage{}, err
	}
	l := c.Status.Labels
	return RunningImage{ContainerID: c.Status.ID, UID: l["io.kubernetes.pod.uid"], Container: l["io.kubernetes.container.name"],
		ImageID: c.Status.ImageID}, nil
}

// JoinCRI adds what the CRI says of pod's container, once the CRI's
// container is that one: same ID, labeled with the same Pod UID and name.
func JoinCRI(pod, cri RunningImage) (RunningImage, error) {
	name := pod.Pod + "/" + pod.Container
	switch {
	case pod.ContainerID == "" && pod.Waiting != "":
		return pod, fmt.Errorf("%s has no container ID yet: %s", name, pod.Waiting)
	case pod.ContainerID == "":
		return pod, fmt.Errorf("%s has no container ID yet", name)
	case cri.ContainerID != pod.ContainerID:
		return pod, fmt.Errorf("%s: the CRI answered for container %s, want %s", name, cri.ContainerID, pod.ContainerID)
	case cri.UID != pod.UID || cri.Container != pod.Container:
		return pod, fmt.Errorf("%s: container %s is labeled Pod UID %s, container %s", name, cri.ContainerID, cri.UID, cri.Container)
	case !configDigest.MatchString(cri.ImageID):
		return pod, fmt.Errorf("%s: container %s has image_id %q, not a config digest", name, cri.ContainerID, cri.ImageID)
	}
	pod.ImageID = cri.ImageID
	return pod, nil
}

// CheckRunningImages returns a problem for each container that is not of
// run runID or does not run the config digest the build recorded for its
// reference, with the repo digest the build pulled it by. It judges the
// running containers, not what a tag names now.
func CheckRunningImages(got []RunningImage, want []WantImage, runID string) []string {
	if len(got) == 0 {
		return []string{"no running containers to check"}
	}
	var p []string
	for _, r := range got {
		name := r.Pod + "/" + r.Container
		i := slices.IndexFunc(want, func(w WantImage) bool { return w.Ref == r.ImageRef })
		switch {
		case r.RunID != runID:
			p = append(p, fmt.Sprintf("%s is of run %q, want %s", name, r.RunID, runID))
		case i < 0:
			p = append(p, fmt.Sprintf("%s runs %s, which the build did not record", name, r.ImageRef))
		case !configDigest.MatchString(r.ImageID) || !configDigest.MatchString(want[i].ConfigDigest):
			p = append(p, fmt.Sprintf("%s: running %q and wanted %q are not both config digests", name, r.ImageID, want[i].ConfigDigest))
		case r.ImageID != want[i].ConfigDigest:
			p = append(p, fmt.Sprintf("%s runs config digest %s (CRI image_id), want %s (the build's config digest)", name, r.ImageID, want[i].ConfigDigest))
		case want[i].RepoDigest != "" && !slices.Contains(r.RepoDigests, want[i].RepoDigest):
			p = append(p, fmt.Sprintf("%s image has repo digests %q, want %s (pinned)", name, r.RepoDigests, want[i].RepoDigest))
		}
	}
	return p
}

// StageRefs returns NAME@DIGEST for each "NAME:TAG DIGEST" line of lists,
// the images a G2 stage loaded on its nodes, as the chart names them.
func StageRefs(lists ...[]byte) []string {
	var refs []string
	for _, b := range lists {
		for l := range strings.Lines(string(b)) {
			f := strings.Fields(l)
			if len(f) != 2 {
				continue
			}
			name := f[0]
			if i := strings.LastIndex(name, ":"); i > strings.LastIndex(name, "/") {
				name = name[:i]
			}
			if ref := name + "@" + f[1]; !slices.Contains(refs, ref) {
				refs = append(refs, ref)
			}
		}
	}
	return refs
}

// CheckStageImages returns a problem for each container in got that does
// not run one of refs, the stage's images, or whose image on its node does
// not have that reference as a repo digest.
func CheckStageImages(got []RunningImage, refs []string) []string {
	var p []string
	for _, r := range got {
		name := r.Pod + "/" + r.Container
		switch {
		case !slices.Contains(refs, r.ImageRef):
			p = append(p, fmt.Sprintf("%s runs %s, which the stage did not load", name, r.ImageRef))
		case !slices.Contains(r.RepoDigests, r.ImageRef):
			p = append(p, fmt.Sprintf("%s runs image %s with repo digests %q, not %s", name, r.ImageID, r.RepoDigests, r.ImageRef))
		}
	}
	return p
}

// CRIImageRepoDigests reads the repo digests of image imageID from crictl
// inspecti -o json run on that image ID, so that they belong to the image
// the container runs, not to whatever a tag names now.
func CRIImageRepoDigests(inspectiJSON []byte, imageID string) ([]string, error) {
	var i struct {
		Status *struct {
			ID          string
			RepoDigests []string
		}
	}
	if err := json.Unmarshal(inspectiJSON, &i); err != nil {
		return nil, err
	}
	if i.Status == nil || i.Status.ID != imageID {
		return nil, fmt.Errorf("crictl inspecti answered for another image, want %s", imageID)
	}
	return i.Status.RepoDigests, nil
}

// CheckUAImage fails unless ref on a ua VM is the image with config digest
// want; a run checks it before a UA starts.
func CheckUAImage(ctx context.Context, rt *containers.Runtime, ref, want string) error {
	id, err := rt.ImageID(ctx, ref)
	if err != nil {
		return err
	}
	return sameConfig("image "+ref, id, want)
}

// CheckUAContainer fails unless container name runs the image with config
// digest want; a run checks it once the UA runs.
func CheckUAContainer(ctx context.Context, rt *containers.Runtime, name, want string) error {
	id, err := rt.ContainerImage(ctx, name)
	if err != nil {
		return err
	}
	return sameConfig("container "+name, id, want)
}

// sameConfig compares podman's image ID, which has no sha256: prefix, with
// a config digest.
func sameConfig(what, id, want string) error {
	if got := "sha256:" + strings.TrimPrefix(id, "sha256:"); !configDigest.MatchString(want) || got != want {
		return fmt.Errorf("%s has config digest %q, want %s", what, got, want)
	}
	return nil
}
