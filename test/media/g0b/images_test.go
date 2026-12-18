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
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
)

const (
	cfgRelay = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	cfgKam   = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	cfgOld   = "sha256:3333333333333333333333333333333333333333333333333333333333333333"
	kamIndex = "ghcr.io/kamailio/kamailio-ci@sha256:232dffbfb979cb74400df0df4c0519470aeb096acb3380388f28627b811084c4"
)

var wantImages = []WantImage{
	{Ref: g0a.RTPengineImage, ConfigDigest: cfgRelay},
	{Ref: kamailiocfg.Image, ConfigDigest: cfgKam, RepoDigest: kamIndex},
}

func relayPodJSON(uid, run, containerID, imageID string) string {
	return fmt.Sprintf(`{"metadata":{"name":"relay-1","uid":%q,"labels":{%q:%q}},
		"spec":{"containers":[{"name":"rtpengine","image":%q}]},
		"status":{"containerStatuses":[{"name":"rtpengine","containerID":%q,"imageID":%q}]}}`,
		uid, RunKey, run, g0a.RTPengineImage, containerID, imageID)
}

func kamPodJSON(static, run, containerID string) string {
	return fmt.Sprintf(`{"metadata":{"name":"kamailio-cp","uid":"api-uid","annotations":{"kubernetes.io/config.mirror":%q,%q:%q}},
		"spec":{"containers":[{"name":"kamailio","image":%q}]},
		"status":{"containerStatuses":[{"name":"kamailio","containerID":%q,"imageID":%q}]}}`,
		static, RunKey, run, kamailiocfg.Image, containerID, kamIndex)
}

func criJSON(id, uid, name, imageID string) string {
	return fmt.Sprintf(`{"status":{"id":%q,"labels":{"io.kubernetes.pod.uid":%q,"io.kubernetes.container.name":%q},"imageId":%q,"imageRef":"x"},"info":{}}`,
		id, uid, name, imageID)
}

// running follows one Pod's container through the CRI, as a run does.
func running(t *testing.T, podJSON, cri string, repoDigests ...string) (RunningImage, error) {
	pods, err := PodContainers([]byte(podJSON))
	if err != nil || len(pods) != 1 {
		t.Fatalf("PodContainers = %+v, %v", pods, err)
	}
	c, err := CRIContainer([]byte(cri))
	if err != nil {
		return RunningImage{}, err
	}
	r, err := JoinCRI(pods[0], c)
	r.RepoDigests = repoDigests
	return r, err
}

func TestRunningImages(t *testing.T) {
	relay, err := running(t, relayPodJSON("u1", testRunID, "containerd://c1", cfgRelay), criJSON("c1", "u1", "rtpengine", cfgRelay))
	if err != nil {
		t.Fatal(err)
	}
	kam, err := running(t, kamPodJSON("s1", testRunID, "containerd://c2"), criJSON("c2", "s1", "kamailio", cfgKam), kamIndex)
	if err != nil {
		t.Fatal(err)
	}
	if relay.Pod != "relay-1" || relay.UID != "u1" || relay.RunID != testRunID || relay.Container != "rtpengine" ||
		relay.ContainerID != "c1" || relay.ImageID != cfgRelay || relay.ImageRef != g0a.RTPengineImage {
		t.Errorf("relay %+v", relay)
	}
	// The mirror Pod's imageID is the index digest; it is kept, not compared.
	if kam.UID != "s1" || kam.PodImageID != kamIndex || kam.ImageID != cfgKam {
		t.Errorf("kamailio %+v", kam)
	}
	if p := CheckRunningImages([]RunningImage{relay, kam}, wantImages, testRunID); len(p) != 0 {
		t.Errorf("CheckRunningImages = %q", p)
	}
}

func TestRunningImagesCases(t *testing.T) {
	for _, tc := range []struct {
		name, pod, cri, want string
		repo                 []string
	}{
		{name: "running container has the old config", want: cfgOld,
			pod: relayPodJSON("u1", testRunID, "containerd://c1", cfgRelay), cri: criJSON("c1", "u1", "rtpengine", cfgOld)},
		{name: "earlier run's Pod", want: "20261207T080000Z-0000",
			pod: relayPodJSON("u1", "20261207T080000Z-0000", "containerd://c1", cfgRelay), cri: criJSON("c1", "u1", "rtpengine", cfgRelay)},
		{name: "Kamailio without the pinned repo digest", want: kamIndex, repo: []string{"ghcr.io/kamailio/kamailio-ci@sha256:0000"},
			pod: kamPodJSON("s1", testRunID, "containerd://c2"), cri: criJSON("c2", "s1", "kamailio", cfgKam)},
	} {
		r, err := running(t, tc.pod, tc.cri, tc.repo...)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if p := CheckRunningImages([]RunningImage{r}, wantImages, testRunID); len(p) != 1 || !strings.Contains(p[0], tc.want) {
			t.Errorf("%s: CheckRunningImages = %q, want one problem naming %s", tc.name, p, tc.want)
		}
	}
	// The local tag moved after the start: what runs is still right.
	r, _ := running(t, relayPodJSON("u1", testRunID, "containerd://c1", "docker.io/x@sha256:9"), criJSON("c1", "u1", "rtpengine", cfgRelay))
	if p := CheckRunningImages([]RunningImage{r}, wantImages, testRunID); len(p) != 0 {
		t.Errorf("a moved tag failed a right container: %q", p)
	}
}

func TestRunningImagesErrors(t *testing.T) {
	for _, tc := range []struct{ name, pod, cri, want string }{
		{"no container ID", relayPodJSON("u1", testRunID, "", cfgRelay), criJSON("c1", "u1", "rtpengine", cfgRelay), "container ID"},
		{"no image_id", relayPodJSON("u1", testRunID, "containerd://c1", cfgRelay), criJSON("c1", "u1", "rtpengine", ""), "image"},
		{"label UID differs", relayPodJSON("u1", testRunID, "containerd://c1", cfgRelay), criJSON("c1", "u9", "rtpengine", cfgRelay), "u9"},
		{"other container", relayPodJSON("u1", testRunID, "containerd://c1", cfgRelay), criJSON("c1", "u1", "sidecar", cfgRelay), "sidecar"},
		{"other container ID", relayPodJSON("u1", testRunID, "containerd://c1", cfgRelay), criJSON("c7", "u1", "rtpengine", cfgRelay), "c7"},
		{"image_id not a digest", relayPodJSON("u1", testRunID, "containerd://c1", cfgRelay), criJSON("c1", "u1", "rtpengine", "sha256:12"), "sha256:12"},
	} {
		if _, err := running(t, tc.pod, tc.cri); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want an error naming %q", tc.name, err, tc.want)
		}
	}
	if _, err := PodContainers([]byte(`{"metadata":{"name":"relay-1"}}`)); err == nil {
		t.Error("PodContainers took a Pod with no UID")
	}
	ri := RunningImage{Pod: "relay-1", UID: "u1", RunID: testRunID, Container: "rtpengine", ContainerID: "c1", ImageID: cfgRelay, ImageRef: "localhost/x:1"}
	if p := CheckRunningImages([]RunningImage{ri}, wantImages, testRunID); len(p) != 1 || !strings.Contains(p[0], "localhost/x:1") {
		t.Errorf("an image the build did not record: %q", p)
	}
	empty := []RunningImage{{Pod: "relay-1", RunID: testRunID, Container: "rtpengine", ImageRef: g0a.RTPengineImage}}
	if p := CheckRunningImages(empty, []WantImage{{Ref: g0a.RTPengineImage}}, testRunID); len(p) != 1 {
		t.Errorf("an empty running and wanted digest: %q, want one problem", p)
	}
	if p := CheckRunningImages(nil, wantImages, testRunID); !slices.ContainsFunc(p, func(s string) bool { return strings.Contains(s, "no running") }) {
		t.Errorf("no containers at all: %q", p)
	}
}

// A relay Pod of the chart installs voip-relay from its init container.
func TestPodContainersInit(t *testing.T) {
	pods, err := PodContainers([]byte(`{"metadata":{"name":"relay-1","uid":"u1"},
		"spec":{"initContainers":[{"name":"install","image":"r@sha256:1"}],"containers":[{"name":"relay","image":"e@sha256:2"}]},
		"status":{"initContainerStatuses":[{"name":"install","containerID":"containerd://i1"}],
			"containerStatuses":[{"name":"relay","containerID":"containerd://c1"}]}}`))
	if err != nil || len(pods) != 2 || pods[0].Container != "install" || pods[0].ImageRef != "r@sha256:1" || pods[0].ContainerID != "i1" ||
		pods[1].ContainerID != "c1" {
		t.Errorf("PodContainers = %+v, %v; want install then relay", pods, err)
	}
}

func TestStageImages(t *testing.T) {
	relay := "localhost/dra-voip/voip-relay@" + cfgOld
	list := "localhost/dra-voip/voip-relay:586953a37444 " + cfgOld + "\nregistry:5000/pg " + cfgKam + "\n"
	refs := StageRefs([]byte(list), []byte(list))
	if want := []string{relay, "registry:5000/pg@" + cfgKam}; !slices.Equal(refs, want) {
		t.Fatalf("StageRefs = %q, want %q", refs, want)
	}
	ok := RunningImage{Pod: "relay-1", Container: "install", ImageRef: relay, ImageID: cfgRelay, RepoDigests: []string{relay}}
	for _, tc := range []struct {
		name string
		r    RunningImage
		want string
	}{
		{"stage's image", ok, ""},
		{"image the stage did not load", RunningImage{Pod: "relay-1", Container: "install", ImageRef: "localhost/x@" + cfgKam}, "did not load"},
		{"image without the stage's digest", RunningImage{Pod: "relay-1", Container: "install", ImageRef: relay, ImageID: cfgKam}, cfgKam},
	} {
		p := CheckStageImages([]RunningImage{tc.r}, refs)
		if tc.want == "" && len(p) > 0 || tc.want != "" && (len(p) != 1 || !strings.Contains(p[0], tc.want)) {
			t.Errorf("%s: CheckStageImages = %q, want a problem naming %q", tc.name, p, tc.want)
		}
	}
}

func TestCRIImageRepoDigests(t *testing.T) {
	got, err := CRIImageRepoDigests([]byte(`{"status":{"id":"`+cfgKam+`","repoTags":["ghcr.io/kamailio/kamailio-ci:6.1.6"],"repoDigests":["`+kamIndex+`"]},"info":{}}`), cfgKam)
	if err != nil || !slices.Equal(got, []string{kamIndex}) {
		t.Errorf("CRIImageRepoDigests = %q, %v", got, err)
	}
	if got, err := CRIImageRepoDigests([]byte(`{"status":{"id":"`+cfgRelay+`"}}`), cfgRelay); err != nil || len(got) != 0 {
		t.Errorf("an imported image with no repo digest: %q, %v", got, err)
	}
	for name, in := range map[string]string{
		"another image": `{"status":{"id":"` + cfgOld + `","repoDigests":["` + kamIndex + `"]}}`,
		"no status":     `{"info":{}}`,
		"not JSON":      `status`,
	} {
		if got, err := CRIImageRepoDigests([]byte(in), cfgKam); err == nil {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestUAImageID(t *testing.T) {
	hex := strings.TrimPrefix(cfgRelay, "sha256:")
	for _, tc := range []struct {
		name, image, container, want string
	}{
		{"same", hex, hex, ""},
		{"image is another", strings.TrimPrefix(cfgOld, "sha256:"), hex, cfgOld},
		{"container runs another", hex, strings.TrimPrefix(cfgOld, "sha256:"), cfgOld},
		{"not a digest", "abc", hex, "abc"},
	} {
		var calls []string
		rt := &containers.Runtime{Name: "podman", Cmd: func(_ context.Context, args ...string) ([]byte, []byte, error) {
			calls = append(calls, strings.Join(args, " "))
			if args[0] == "image" {
				return []byte(tc.image + "\n"), nil, nil
			}
			return []byte(tc.container + "\n"), nil, nil
		}}
		err := errors.Join(CheckUAImage(t.Context(), rt, g0a.PjsuaImage, cfgRelay), CheckUAContainer(t.Context(), rt, "dravoip-g0b-ua-a", cfgRelay))
		if (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want an error naming %q", tc.name, err, tc.want)
		}
		want := []string{"image inspect --format {{.Id}} " + g0a.PjsuaImage, "container inspect --format {{.Image}} dravoip-g0b-ua-a"}
		if !slices.Equal(calls, want) {
			t.Errorf("%s: podman calls %q, want %q", tc.name, calls, want)
		}
	}
	empty := &containers.Runtime{Name: "podman", Cmd: func(context.Context, ...string) ([]byte, []byte, error) {
		return []byte("sha256:\n"), nil, nil
	}}
	if err := CheckUAImage(t.Context(), empty, g0a.PjsuaImage, "sha256:"); err == nil {
		t.Error("CheckUAImage matched an empty ID to an empty digest")
	}
	failing := &containers.Runtime{Name: "podman", Cmd: func(context.Context, ...string) ([]byte, []byte, error) {
		return nil, nil, errors.New("ssh: connection lost")
	}}
	if err := CheckUAImage(t.Context(), failing, g0a.PjsuaImage, cfgRelay); err == nil {
		t.Error("CheckUAImage passed when podman failed")
	}
}
