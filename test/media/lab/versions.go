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
	CRIToolsSHA256        string `json:"criToolsSHA256"`
	KubernetesCNIDeb      string `json:"kubernetesCNIDeb"`
	KubernetesCNISHA256   string `json:"kubernetesCNISHA256"`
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
		Containerd:            "2.3.9",
		ContainerdSHA256:      "53b589b39b35444d712dfc605754adb72b866fe14b09b991706ef50475fa5736",
		Runc:                  "1.5.4",
		RuncSHA256:            "cb3340bc6f990d86cb1bd0167f2e74fdf0c035238adac367960f623838f95a1c",
		K8sRepo:               "https://pkgs.k8s.io/core:/stable:/v1.38/deb/",
		K8sKeyFingerprint:     "DE15B14486CD377B9E876E1A234654DA9A296436",
		K8sKeySHA256Seen:      "63eefeef53f8cdf335fea58407ddfc47b2405eefb470f22ea157f7f1c0822f53",
		Kubernetes:            "v1.38.0",
		KubeDeb:               "1.38.0-1.1",
		KubeadmDebSHA256:      "1997947caba6e746259e8f4d076683f3e15312a7daa37f035f95a2633ad790dd",
		KubeletDebSHA256:      "fa63cc368a8b37aba3c73b60fdf075000ae93890a85b900bdad5bca5876b610c",
		KubectlDebSHA256:      "de4c089eeb040a64a6431ee67776e723363591af5133c99830ed304764f4247c",
		CRIToolsDeb:           "1.38.0-1.1",
		CRIToolsSHA256:        "706d1bd04e39753b66afff70802e27c17aa63a777952d3e5f7e79d4eb7a1ebfe",
		KubernetesCNIDeb:      "1.9.1-1.1",
		KubernetesCNISHA256:   "4cd72d8cef4499d3dc410874287b40e8b4241e0772938c5820cbee37986c1d93",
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
// probes to a VM: the initial value, until oracle-v1.json fixes it.
const BuildEpsilonMax = 20 * time.Millisecond

// BuildRateBound is R, the bound on the rate between a VM's clock and the
// host's that ε_rel assumes: 0.25, the initial value the owner
// approved on 2026-12-04.
const BuildRateBound = 0.25
