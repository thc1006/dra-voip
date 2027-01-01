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
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	labfiles "github.com/thc1006/dra-voip/hack/lab"
)

func TestDefaultVersions(t *testing.T) {
	want := Versions{
		BaseImageName:         "debian-13-genericcloud-amd64-20261130-2678.qcow2",
		BaseImageURL:          "https://cloud.debian.org/images/cloud/trixie/20261130-2678/debian-13-genericcloud-amd64-20261130-2678.qcow2",
		BaseImageSHA512:       "f5bb8e84eb2b99de53f38b2cfaad68364bdcebace3007235c367678f03b628d18b09fc20ee214c25c85a6f3e6eb4cdb68fce9978337e8939ca1f35d76ecf8407",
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
	got := DefaultVersions()
	if got != want {
		t.Errorf("DefaultVersions() =\n%+v\nwant\n%+v", got, want)
	}
	hex64 := regexp.MustCompile(`(^|@sha256:)[0-9a-f]{64}$`)
	v := reflect.ValueOf(got)
	for i := range v.NumField() {
		name, val := v.Type().Field(i).Name, v.Field(i).String()
		if strings.Contains(name, "SHA256") || strings.HasPrefix(name, "Flannel") && strings.HasSuffix(name, "Image") {
			if !hex64.MatchString(val) {
				t.Errorf("%s = %q, want 64 lowercase hex digits", name, val)
			}
		}
		if val == "" {
			t.Errorf("%s is empty", name)
		}
	}
}

func TestEnvSorted(t *testing.T) {
	env := string(DefaultVersions().Env())
	if !strings.HasSuffix(env, "\n") {
		t.Fatalf("Env() does not end in a newline:\n%s", env)
	}
	var keys []string
	for l := range strings.Lines(env) {
		k, v, ok := strings.Cut(strings.TrimSuffix(l, "\n"), "=")
		if !ok || !regexp.MustCompile(`^DRAVOIP_[A-Z0-9_]+$`).MatchString(k) || v == "" || strings.ContainsAny(v, " \t\"'\\$`") {
			t.Errorf("line %q is not DRAVOIP_KEY=value without blanks or quotes", l)
		}
		keys = append(keys, k)
	}
	want := []string{"DRAVOIP_CONTAINERD_SHA256", "DRAVOIP_CONTAINERD_VERSION", "DRAVOIP_CRI_TOOLS_DEB",
		"DRAVOIP_DEBIAN_SNAPSHOT", "DRAVOIP_K8S_KEY_FINGERPRINT", "DRAVOIP_K8S_REPO", "DRAVOIP_KUBERNETES_CNI_DEB",
		"DRAVOIP_KUBE_DEB", "DRAVOIP_RUNC_SHA256", "DRAVOIP_RUNC_VERSION"}
	if !slices.Equal(keys, want) || !slices.IsSorted(keys) {
		t.Errorf("Env() keys = %q, want %q", keys, want)
	}
}

func TestEmptyLibvirtTable(t *testing.T) {
	b, err := labfiles.EmptyLibvirtTable()
	if err != nil {
		t.Fatal(err)
	}
	for l := range bytes.Lines(b) {
		if s := strings.TrimSpace(string(l)); s != "" && !strings.HasPrefix(s, "#") {
			if s != "table ip libvirt_network {" {
				t.Errorf("first rule line %q", s)
			}
			return
		}
	}
	t.Error("no rule line")
}

func TestEnvCoversInstallScript(t *testing.T) {
	files, err := labfiles.Load()
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]bool{}
	for l := range strings.Lines(string(DefaultVersions().Env())) {
		k, _, _ := strings.Cut(l, "=")
		env[k] = false
	}
	for _, m := range regexp.MustCompile(`\$\{?(DRAVOIP_[A-Z0-9_]+)`).FindAllStringSubmatch(string(files.Install), -1) {
		// The file path prefix of the tests and the deadline are no versions.
		if k := m[1]; k != "DRAVOIP_ROOT" && k != "DRAVOIP_DEADLINE_S" {
			if _, ok := env[k]; !ok {
				t.Errorf("install.sh reads %s, which Env does not write", k)
			}
			env[k] = true
		}
	}
	for k, used := range env {
		if !used {
			t.Errorf("Env writes %s, which install.sh never reads", k)
		}
	}
}

func TestLoadVMFiles(t *testing.T) {
	f, err := labfiles.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(f.Install, []byte("#!/usr/bin/env bash\n")) {
		t.Errorf("install script starts with %.40q", f.Install)
	}
	if !bytes.Contains(f.ContainerdUnit, []byte("\nExecStart=/usr/local/bin/containerd\n")) ||
		!bytes.Contains(f.ContainerdUnit, []byte("\n[Install]\nWantedBy=multi-user.target\n")) {
		t.Errorf("containerd unit:\n%s", f.ContainerdUnit)
	}
}
