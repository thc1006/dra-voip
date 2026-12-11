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

package lab

import (
	"bytes"
	"fmt"
	"time"
)

// Versions are the pinned versions and hashes of what a lab is built from.
// The flannel images are full references with their index digest.
// K8sKeySHA256Seen is the hash of Release.key as first read, kept only as a
// record: the key is checked by fingerprint and expiry.
type Versions struct {
	BaseImageName         string `json:"baseImageName"`
	BaseImageURL          string `json:"baseImageURL"`
	BaseImageSHA512       string `json:"baseImageSHA512"`
	DebianSnapshot        string `json:"debianSnapshot"`
	Containerd            string `json:"containerd"`
	ContainerdSHA256      string `json:"containerdSHA256"`
	Runc                  string `json:"runc"`
	RuncSHA256            string `json:"runcSHA256"`
	K8sRepo               string `json:"k8sRepo"`
	K8sKeyFingerprint     string `json:"k8sKeyFingerprint"`
	K8sKeySHA256Seen      string `json:"k8sKeySHA256Seen"`
	Kubernetes            string `json:"kubernetes"`
	KubeDeb               string `json:"kubeDeb"`
	KubeadmDebSHA256      string `json:"kubeadmDebSHA256"`
	KubeletDebSHA256      string `json:"kubeletDebSHA256"`
	KubectlDebSHA256      string `json:"kubectlDebSHA256"`
	CRIToolsDeb           string `json:"criToolsDeb"`
	KubernetesCNIDeb      string `json:"kubernetesCNIDeb"`
	Flannel               string `json:"flannel"`
	FlannelManifestURL    string `json:"flannelManifestURL"`
	FlannelManifestSHA256 string `json:"flannelManifestSHA256"`
	FlannelImage          string `json:"flannelImage"`
	FlannelCNIImage       string `json:"flannelCNIImage"`
}

// DefaultVersions returns the versions this lab is pinned to.
func DefaultVersions() Versions {
	return Versions{
		BaseImageName:         BaseImageName,
		BaseImageURL:          BaseImageURL,
		BaseImageSHA512:       BaseImageSHA512,
		DebianSnapshot:        "20261201T000000Z",
		Containerd:            "2.3.8",
		ContainerdSHA256:      "71ff9e76ddf3091f3e8a19dac67a13ebdaa2c3c6d1202b582d30321208fe6597",
		Runc:                  "1.5.3",
		RuncSHA256:            "50dcc0b257d724fe07f3852c2dda52340223f038227c7572644eec870741223e",
		K8sRepo:               "https://pkgs.k8s.io/core:/stable:/v1.37/deb/",
		K8sKeyFingerprint:     "DE15B14486CD377B9E876E1A234654DA9A296436",
		K8sKeySHA256Seen:      "7627818cf7bae52f9008c93e8b1f961f53dea11d40891778de216fb1b43be54d",
		Kubernetes:            "v1.37.4",
		KubeDeb:               "1.37.4-1.1",
		KubeadmDebSHA256:      "6d3d87649c87bd049ed36a924a8e0db67952f925c07d2e84274f5c746fce947c",
		KubeletDebSHA256:      "4c57e7f9edf87cfb0bd4cdaad6c6fdf1a999d546eaf3cfbc147738f5c2475dcb",
		KubectlDebSHA256:      "c739d848a3f7bad922a769e881e41f0262c5d8fbe49db14d79b49abccf278aa6",
		CRIToolsDeb:           "1.37.0-1.1",
		KubernetesCNIDeb:      "1.9.1-1.1",
		Flannel:               "v0.28.11",
		FlannelManifestURL:    "https://github.com/flannel-io/flannel/releases/download/v0.28.11/kube-flannel.yml",
		FlannelManifestSHA256: "bc9e5462c8d09ee79d5bf29cefd9e31a6da109fbdebc358cca957d4ea0328133",
		FlannelImage:          "ghcr.io/flannel-io/flannel:v0.28.11@sha256:b1a9ddf5f93425acff2ab79c01cc5660ef15bbb1bd4503d8c31522fc8ef16310",
		FlannelCNIImage:       "ghcr.io/flannel-io/flannel-cni-plugin:v1.10.0-flannel1@sha256:ec045a03f34228c2f9e357fbe6c3681935c70038c412ef24fc07de9e109d03ce",
	}
}

// Env returns /etc/dravoip/versions.env for the VM install script: one
// KEY=value line per value it reads, sorted by key byte by byte.
func (v Versions) Env() []byte {
	var b bytes.Buffer
	for _, kv := range [][2]string{
		{"DRAVOIP_CONTAINERD_SHA256", v.ContainerdSHA256},
		{"DRAVOIP_CONTAINERD_VERSION", v.Containerd},
		{"DRAVOIP_CRI_TOOLS_DEB", v.CRIToolsDeb},
		{"DRAVOIP_DEBIAN_SNAPSHOT", v.DebianSnapshot},
		{"DRAVOIP_K8S_KEY_FINGERPRINT", v.K8sKeyFingerprint},
		{"DRAVOIP_K8S_REPO", v.K8sRepo},
		{"DRAVOIP_KUBERNETES_CNI_DEB", v.KubernetesCNIDeb},
		{"DRAVOIP_KUBE_DEB", v.KubeDeb},
		{"DRAVOIP_RUNC_SHA256", v.RuncSHA256},
		{"DRAVOIP_RUNC_VERSION", v.Runc},
	} {
		fmt.Fprintf(&b, "%s=%s\n", kv[0], kv[1])
	}
	return b.Bytes()
}

// BuildEpsilonMax is the largest ε_rel the build check allows over 10 s of
// probes to a VM: the initial value of design section 8.1, until
// oracle-v1.json fixes it.
const BuildEpsilonMax = 20 * time.Millisecond

// BuildRateBound is R, the bound on the rate between a VM's clock and the
// host's that ε_rel assumes: 0.25, the initial value of design section 8.1
// the owner approved on 2026-12-04.
const BuildRateBound = 0.25
