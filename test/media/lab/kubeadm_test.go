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
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"regexp"
	"strings"
	"testing"
	"time"
)

// kubeadmDocs splits kubeadm config at its document separators, as kubeadm
// does, and decodes each document.
func kubeadmDocs(t *testing.T, b []byte) []map[string]any {
	t.Helper()
	var docs []map[string]any
	for d := range strings.SplitSeq(string(b), "---\n") {
		var m map[string]any
		dec := json.NewDecoder(strings.NewReader(d))
		dec.UseNumber()
		if err := dec.Decode(&m); err != nil {
			t.Fatalf("%v in document\n%s", err, d)
		}
		docs = append(docs, m)
	}
	return docs
}

// field returns the JSON of the value at the dotted path in m.
func field(t *testing.T, m map[string]any, path string) string {
	t.Helper()
	var v any = m
	for k := range strings.SplitSeq(path, ".") {
		mm, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("%s: %s is not an object", path, k)
		}
		v = mm[k]
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const testToken = "abcdef.0123456789abcdef"

func TestKubeadmInit(t *testing.T) {
	b, err := KubeadmInit(G0b(), DefaultVersions(), testToken)
	if err != nil {
		t.Fatal(err)
	}
	docs := kubeadmDocs(t, b)
	if len(docs) != 3 {
		t.Fatalf("%d documents, want 3", len(docs))
	}
	for i, want := range []map[string]string{{
		"apiVersion":                        `"kubeadm.k8s.io/v1beta4"`,
		"kind":                              `"InitConfiguration"`,
		"bootstrapTokens":                   `[{"token":"abcdef.0123456789abcdef","ttl":"2h0m0s"}]`,
		"localAPIEndpoint":                  `{"advertiseAddress":"10.78.0.10","bindPort":6443}`,
		"nodeRegistration.name":             `"cp"`,
		"nodeRegistration.criSocket":        `"unix:///run/containerd/containerd.sock"`,
		"nodeRegistration.kubeletExtraArgs": `[{"name":"node-ip","value":"10.78.0.10"}]`,
		"timeouts":                          `{"controlPlaneComponentHealthCheck":"10m0s","kubernetesAPICall":"5m0s"}`,
	}, {
		"apiVersion":           `"kubeadm.k8s.io/v1beta4"`,
		"kind":                 `"ClusterConfiguration"`,
		"kubernetesVersion":    `"v1.38.0"`,
		"controlPlaneEndpoint": `"10.78.0.10:6443"`,
		"apiServer":            `{"extraArgs":[{"name":"event-ttl","value":"24h"}]}`,
		"networking":           `{"podSubnet":"10.244.0.0/16","serviceSubnet":"10.96.0.0/12"}`,
	}, {
		"apiVersion":   `"kubelet.config.k8s.io/v1beta1"`,
		"kind":         `"KubeletConfiguration"`,
		"cgroupDriver": `"systemd"`,
		"logging":      `{"verbosity":4}`,
	}} {
		for path, w := range want {
			if got := field(t, docs[i], path); got != w {
				t.Errorf("document %d %s = %s, want %s", i, path, got, w)
			}
		}
	}
	if _, err := KubeadmInit(G0b(), DefaultVersions(), "abcdef.0123456789ABCDEF"); err == nil {
		t.Error("an uppercase token did not fail")
	}
	v := DefaultVersions()
	v.Kubernetes = "v1.99.1"
	if b, err := KubeadmInit(G0b(), v, testToken); err != nil || field(t, kubeadmDocs(t, b)[1], "kubernetesVersion") != `"v1.99.1"` {
		t.Errorf("KubeadmInit with Kubernetes v1.99.1: %v", err)
	}
	for _, k := range []string{"", "1.37.3", "v1.37", "v1.37.3\n", "v1.37.3 x"} {
		v.Kubernetes = k
		if _, err := KubeadmInit(G0b(), v, testToken); err == nil {
			t.Errorf("Kubernetes version %q did not fail", k)
		}
	}
}

func TestNewBootstrapToken(t *testing.T) {
	src := bytes.Repeat([]byte{0, 35, 36, 251, 252, 255, 7}, 10)
	a, err := NewBootstrapToken(bytes.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewBootstrapToken(bytes.NewReader(src))
	if !regexp.MustCompile(`^[a-z0-9]{6}\.[a-z0-9]{16}$`).MatchString(a) || a != b {
		t.Errorf("tokens %q and %q", a, b)
	}
	if _, err := NewBootstrapToken(bytes.NewReader(src[:10])); err == nil {
		t.Error("a short random source did not fail")
	}
	// Bytes 252 to 255 would make the first four characters likelier.
	var skewed []byte
	for i := range 22 {
		skewed = append(skewed, 252, 253, 254, 255, byte(i))
	}
	if tok, err := NewBootstrapToken(bytes.NewReader(skewed)); err != nil || tok != "abcdef.ghijklmnopqrstuv" {
		t.Errorf("token from bytes 252 to 255 and 0 to 21 = %q, %v; want abcdef.ghijklmnopqrstuv", tok, err)
	}
}

func TestKubeadmJoin(t *testing.T) {
	l := G0b()
	hash := "sha256:" + strings.Repeat("ab", 32)
	v, _ := l.VM("worker-a")
	b, err := KubeadmJoin(l, v, testToken, hash)
	if err != nil {
		t.Fatal(err)
	}
	docs := kubeadmDocs(t, b)
	if len(docs) != 1 {
		t.Fatalf("%d documents, want 1", len(docs))
	}
	for path, w := range map[string]string{
		"apiVersion": `"kubeadm.k8s.io/v1beta4"`,
		"kind":       `"JoinConfiguration"`,
		"discovery.bootstrapToken": `{"apiServerEndpoint":"10.78.0.10:6443","caCertHashes":["` + hash +
			`"],"token":"abcdef.0123456789abcdef"}`,
		"nodeRegistration": `{"criSocket":"unix:///run/containerd/containerd.sock","kubeletExtraArgs":[{"name":"node-ip","value":"10.78.0.11"}],"name":"worker-a"}`,
		"timeouts":         `{"discovery":"10m0s","tlsBootstrap":"10m0s"}`,
	} {
		if got := field(t, docs[0], path); got != w {
			t.Errorf("%s = %s, want %s", path, got, w)
		}
	}
	for _, vm := range []string{"cp", "ua-1"} {
		v, _ := l.VM(vm)
		if _, err := KubeadmJoin(l, v, testToken, hash); err == nil {
			t.Errorf("join config for %s did not fail", vm)
		}
	}
	if _, err := KubeadmJoin(l, v, testToken, strings.Repeat("ab", 32)); err == nil {
		t.Error("a CA hash without sha256: did not fail")
	}
}

func TestCACertHash(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "kubernetes"},
		NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	spki, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(spki)
	got, err := CACertHash(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	if want := "sha256:" + hex.EncodeToString(sum[:]); err != nil || got != want {
		t.Errorf("CACertHash = %q, %v; want %q", got, err, want)
	}
	for name, in := range map[string][]byte{
		"DER":         der,
		"private key": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}),
		"bad cert":    pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der[:20]}),
	} {
		if _, err := CACertHash(in); err == nil {
			t.Errorf("%s did not fail", name)
		}
	}
}

// flannelManifest is laid out like the v0.28.11 release manifest: list
// items at six spaces, their keys at eight, image before name in the
// init containers.
const flannelManifest = `apiVersion: v1
data:
  net-conf.json: |
    {
      "Network": "10.244.0.0/16",
      "EnableNFTables": false,
      "Backend": {
        "Type": "vxlan"
      }
    }
kind: ConfigMap
---
apiVersion: apps/v1
kind: DaemonSet
spec:
  template:
    spec:
      containers:
      - args:
        - --ip-masq
        - --kube-subnet-mgr
        command:
        - /opt/bin/flanneld
        env:
        - name: POD_NAME
          valueFrom:
            fieldRef:
              fieldPath: metadata.name
        image: ghcr.io/flannel-io/flannel:v0.28.11
        name: kube-flannel
        securityContext:
          privileged: false
      hostNetwork: true
      initContainers:
      - args:
        - -f
        - /flannel
        - /opt/cni/bin/flannel
        command:
        - cp
        image: ghcr.io/flannel-io/flannel-cni-plugin:v1.10.0-flannel1
        name: install-cni-plugin
      - args:
        - -f
        - /etc/kube-flannel/cni-conf.json
        - /etc/cni/net.d/10-flannel.conflist
        command:
        - cp
        image: ghcr.io/flannel-io/flannel:v0.28.11
        name: install-cni
      serviceAccountName: flannel
`

func flannelDigests() map[string]string {
	v := DefaultVersions()
	return map[string]string{"kube-flannel": v.FlannelImage, "install-cni": v.FlannelImage, "install-cni-plugin": v.FlannelCNIImage}
}

func TestPatchFlannel(t *testing.T) {
	out, err := PatchFlannel([]byte(flannelManifest), "mgmt0", flannelDigests())
	if err != nil {
		t.Fatal(err)
	}
	v := DefaultVersions()
	want := strings.NewReplacer(
		"        - --kube-subnet-mgr\n", "        - --kube-subnet-mgr\n        - --iface=mgmt0\n",
		"image: ghcr.io/flannel-io/flannel:v0.28.11\n", "image: "+v.FlannelImage+"\n",
		"image: ghcr.io/flannel-io/flannel-cni-plugin:v1.10.0-flannel1\n", "image: "+v.FlannelCNIImage+"\n",
	).Replace(flannelManifest)
	if string(out) != want {
		t.Errorf("patched manifest:\n%s\nwant\n%s", out, want)
	}
	if strings.Count(string(out), "--iface") != 1 {
		t.Errorf("%d --iface lines", strings.Count(string(out), "--iface"))
	}
	for l := range strings.Lines(string(out)) {
		if strings.Contains(l, "image:") && !strings.Contains(l, "@sha256:") {
			t.Errorf("image without digest: %q", l)
		}
	}
	plugin := "        image: ghcr.io/flannel-io/flannel-cni-plugin:v1.10.0-flannel1\n        name: install-cni-plugin\n"
	// installCNI is the whole install-cni item.
	installCNI := flannelManifest[strings.LastIndex(flannelManifest, "      - args:\n        - -f\n"):strings.Index(flannelManifest, "      serviceAccountName:")]
	for name, m := range map[string]string{
		"no install-cni":    strings.Replace(flannelManifest, "        name: install-cni\n", "", 1),
		"fourth container":  strings.Replace(flannelManifest, "      serviceAccountName:", "      - image: busybox:1\n        name: extra\n      serviceAccountName:", 1),
		"other repository":  strings.Replace(flannelManifest, "flannel-cni-plugin:v1.10.0-flannel1", "flannel:v0.28.11", 1),
		"two images":        strings.Replace(flannelManifest, plugin, "        image: x:1\n"+plugin, 1),
		"no subnet manager": strings.Replace(flannelManifest, "        - --kube-subnet-mgr\n", "", 1),
		"two subnet mgrs":   strings.Replace(flannelManifest, "        - --kube-subnet-mgr\n", "        - --kube-subnet-mgr\n        - --kube-subnet-mgr\n", 1),
		"other network":     strings.Replace(flannelManifest, "10.244.0.0/16", "10.245.0.0/16", 1),
		"iface already":     strings.Replace(flannelManifest, "        - --ip-masq\n", "        - --ip-masq\n        - --iface=eth0\n", 1),
		"init indented":     strings.ReplaceAll(flannelManifest, "      - args:\n        - -f", "        - args:\n          - -f"),
		"install-cni gone":  strings.Replace(flannelManifest, installCNI, "", 1),
		"init swapped":      strings.Replace(strings.Replace(flannelManifest, installCNI, "", 1), "      initContainers:\n", "      initContainers:\n"+installCNI, 1),
	} {
		if _, err := PatchFlannel([]byte(m), "mgmt0", flannelDigests()); err == nil {
			t.Errorf("%s did not fail", name)
		}
	}
	if _, err := PatchFlannel([]byte(flannelManifest), "mgmt 0", flannelDigests()); err == nil {
		t.Error("an interface name with a space did not fail")
	}
}

func TestFlannelManifestPinned(t *testing.T) {
	v := DefaultVersions()
	if _, err := PatchFlannelPinned([]byte(flannelManifest), v); err == nil {
		t.Error("a manifest that is not the pinned one did not fail")
	}
	sum := sha256.Sum256([]byte(flannelManifest))
	v.FlannelManifestSHA256 = hex.EncodeToString(sum[:])
	if out, err := PatchFlannelPinned([]byte(flannelManifest), v); err != nil || !strings.Contains(string(out), "--iface=mgmt0") {
		t.Errorf("PatchFlannelPinned = %v", err)
	}
}

// flannelDaemonSet is the DaemonSet as the API returns it, cut down.
func flannelDaemonSet(v Versions) string {
	return `{"kind":"DaemonSet","spec":{"template":{"spec":{
"initContainers":[
 {"name":"install-cni-plugin","image":"` + v.FlannelCNIImage + `","args":["-f","/flannel","/opt/cni/bin/flannel"]},
 {"name":"install-cni","image":"` + v.FlannelImage + `","args":["-f","/etc/kube-flannel/cni-conf.json","/etc/cni/net.d/10-flannel.conflist"]}],
"containers":[
 {"name":"kube-flannel","image":"` + v.FlannelImage + `","args":["--ip-masq","--kube-subnet-mgr","--iface=mgmt0"]}]}}}}`
}

func TestCheckFlannelDaemonSet(t *testing.T) {
	v := DefaultVersions()
	ds := flannelDaemonSet(v)
	if err := CheckFlannelDaemonSet([]byte(ds), v, "mgmt0"); err != nil {
		t.Fatal(err)
	}
	for name, d := range map[string]string{
		"no install-cni": strings.Replace(ds, `"name":"install-cni",`, `"name":"other",`, 1),
		"init swapped": strings.NewReplacer(`"name":"install-cni-plugin","image":"`+v.FlannelCNIImage, `"name":"install-cni","image":"`+v.FlannelImage,
			`"name":"install-cni","image":"`+v.FlannelImage, `"name":"install-cni-plugin","image":"`+v.FlannelCNIImage).Replace(ds),
		"no kube-flannel": strings.Replace(ds, `"name":"kube-flannel",`, `"name":"other",`, 1),
		"tagged image":    strings.Replace(ds, v.FlannelCNIImage, "ghcr.io/flannel-io/flannel-cni-plugin:v1.10.0-flannel1", 1),
		"swapped images":  strings.Replace(ds, `"install-cni","image":"`+v.FlannelImage, `"install-cni","image":"`+v.FlannelCNIImage, 1),
		"two ifaces":      strings.Replace(ds, `"--iface=mgmt0"`, `"--iface=mgmt0","--iface=eth0"`, 1),
		"other iface":     strings.Replace(ds, `"--iface=mgmt0"`, `"--iface=eth0"`, 1),
		"no iface":        strings.Replace(ds, `,"--iface=mgmt0"`, ``, 1),
		"extra container": strings.Replace(ds, `"containers":[`, `"containers":[{"name":"x","image":"x"},`, 1),
		"not a DaemonSet": `[]`,
	} {
		if err := CheckFlannelDaemonSet([]byte(d), v, "mgmt0"); err == nil {
			t.Errorf("%s did not fail", name)
		}
	}
}
