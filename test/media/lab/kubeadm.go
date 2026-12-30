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
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

const (
	kubeadmAPI = "kubeadm.k8s.io/v1beta4"
	criSocket  = "unix:///run/containerd/containerd.sock"
)

var (
	bootstrapToken = regexp.MustCompile(`^[a-z0-9]{6}\.[a-z0-9]{16}$`)
	k8sVersion     = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
)

// NewBootstrapToken returns a kubeadm bootstrap token,
// [a-z0-9]{6}.[a-z0-9]{16}, from the random bytes of r. Bytes of 252 and
// above are skipped, so every character is equally likely.
func NewBootstrapToken(r io.Reader) (string, error) {
	const chars = "abcdefghijklmnopqrstuvwxyz0123456789"
	tok := make([]byte, 0, 23)
	var b [1]byte
	for len(tok) < 23 {
		if len(tok) == 6 {
			tok = append(tok, '.')
			continue
		}
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return "", fmt.Errorf("bootstrap token: %w", err)
		}
		if b[0] < 252 {
			tok = append(tok, chars[b[0]%36])
		}
	}
	return string(tok), nil
}

type kubeletArg struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type nodeRegistration struct {
	Name             string       `json:"name"`
	CRISocket        string       `json:"criSocket"`
	KubeletExtraArgs []kubeletArg `json:"kubeletExtraArgs"`
}

// controlPlane returns the lab's one control-plane VM.
func (l Lab) controlPlane() (VM, error) {
	var cps []VM
	for _, v := range l.VMs {
		if v.Role == RoleControlPlane {
			cps = append(cps, v)
		}
	}
	if len(cps) != 1 {
		return VM{}, fmt.Errorf("lab has %d control-plane VMs, want 1", len(cps))
	}
	return cps[0], nil
}

func register(v VM) nodeRegistration {
	return nodeRegistration{v.Name, criSocket, []kubeletArg{{"node-ip", v.Mgmt.String()}}}
}

// KubeadmInit returns the kubeadm init config of the lab's control plane:
// InitConfiguration, ClusterConfiguration and KubeletConfiguration as JSON
// documents between YAML document separators. Every node uses its lab-mgmt
// address. The API call timeout is 5 minutes, as one minute was too short
// on a host under IO load. The API server keeps an Event for 24 hours, so
// that a run can read its Events after a call of over an hour. kubelet logs
// at verbosity 4, set in its config file so that the hash of that file
// records it. The Kubernetes version is v.Kubernetes.
func KubeadmInit(l Lab, v Versions, token string) ([]byte, error) {
	if !bootstrapToken.MatchString(token) {
		return nil, errors.New("bootstrap token is not [a-z0-9]{6}.[a-z0-9]{16}")
	}
	if !k8sVersion.MatchString(v.Kubernetes) {
		return nil, fmt.Errorf("kubernetesVersion %q is not v<major>.<minor>.<patch>", v.Kubernetes)
	}
	cp, err := l.controlPlane()
	if err != nil {
		return nil, err
	}
	endpoint := netip.AddrPortFrom(cp.Mgmt, 6443).String()
	var out bytes.Buffer
	for i, doc := range []any{
		map[string]any{
			"apiVersion":       kubeadmAPI,
			"kind":             "InitConfiguration",
			"bootstrapTokens":  []map[string]string{{"token": token, "ttl": "2h0m0s"}},
			"localAPIEndpoint": map[string]any{"advertiseAddress": cp.Mgmt.String(), "bindPort": 6443},
			"nodeRegistration": register(cp),
			"timeouts":         map[string]string{"controlPlaneComponentHealthCheck": "10m0s", "kubernetesAPICall": "5m0s"},
		},
		map[string]any{
			"apiVersion":           kubeadmAPI,
			"kind":                 "ClusterConfiguration",
			"kubernetesVersion":    v.Kubernetes,
			"controlPlaneEndpoint": endpoint,
			"apiServer":            map[string]any{"extraArgs": []map[string]string{{"name": "event-ttl", "value": "24h"}}},
			"networking":           map[string]string{"podSubnet": "10.244.0.0/16", "serviceSubnet": "10.96.0.0/12"},
		},
		map[string]any{
			"apiVersion":   "kubelet.config.k8s.io/v1beta1",
			"kind":         "KubeletConfiguration",
			"cgroupDriver": "systemd",
			"logging":      map[string]int{"verbosity": 4},
		},
	} {
		b, err := writeJSON("", doc)
		if err != nil {
			return nil, err
		}
		if i > 0 {
			out.WriteString("---\n")
		}
		out.Write(b)
	}
	return out.Bytes(), nil
}

var caCertHash = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// KubeadmJoin returns the kubeadm join config of worker v: bootstrap token
// discovery against the control plane's lab-mgmt address, pinned to the
// cluster CA by caHash, and the same node registration as on the control
// plane. TLS bootstrap and discovery may take 10 minutes each.
func KubeadmJoin(l Lab, v VM, token, caHash string) ([]byte, error) {
	if v.Role != RoleWorker {
		return nil, fmt.Errorf("lab VM %s is a %s, not a worker", v.Name, v.Role)
	}
	if !bootstrapToken.MatchString(token) {
		return nil, errors.New("bootstrap token is not [a-z0-9]{6}.[a-z0-9]{16}")
	}
	if !caCertHash.MatchString(caHash) {
		return nil, fmt.Errorf("CA hash %q is not sha256: and 64 lowercase hex digits", caHash)
	}
	cp, err := l.controlPlane()
	if err != nil {
		return nil, err
	}
	return writeJSON("", map[string]any{
		"apiVersion": kubeadmAPI,
		"kind":       "JoinConfiguration",
		"discovery": map[string]any{"bootstrapToken": map[string]any{
			"apiServerEndpoint": netip.AddrPortFrom(cp.Mgmt, 6443).String(),
			"token":             token,
			"caCertHashes":      []string{caHash},
		}},
		"nodeRegistration": register(v),
		"timeouts":         map[string]string{"tlsBootstrap": "10m0s", "discovery": "10m0s"},
	})
}

// CACertHash returns the hash kubeadm join pins the cluster CA by:
// sha256: and the hex SHA-256 of the certificate's SubjectPublicKeyInfo.
func CACertHash(caPEM []byte) (string, error) {
	block, _ := pem.Decode(caPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return "", errors.New("CA is not a PEM certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return "", fmt.Errorf("CA: %w", err)
	}
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// flannelContainers are the containers of the pinned flannel DaemonSet,
// by the list they are in.
var flannelContainers = map[string][]string{
	"containers":     {"kube-flannel"},
	"initContainers": {"install-cni-plugin", "install-cni"},
}

type flannelItem struct {
	list                  string
	names, images, subnet []int
}

// PatchFlannel pins the images of the flannel release manifest to the
// references in digests, by container name, and makes kube-flannel use
// interface iface. It reads only the layout of the pinned manifest: list
// items at six spaces, their keys at eight. Anything else, or a container,
// image, argument or pod network other than expected, is an error.
func PatchFlannel(manifest []byte, iface string, digests map[string]string) ([]byte, error) {
	if !ifName.MatchString(iface) {
		return nil, fmt.Errorf("flannel interface %q is not an interface name", iface)
	}
	lines := strings.SplitAfter(string(manifest), "\n")
	var items []*flannelItem
	var cur *flannelItem
	list, subnets, network := "", 0, 0
	for i, l := range lines {
		body := strings.TrimSuffix(l, "\n")
		key := ""
		switch {
		case body == "      containers:" || body == "      initContainers:":
			list, cur = strings.TrimSuffix(strings.TrimSpace(body), ":"), nil
			continue
		case list != "" && strings.HasPrefix(body, "      - "):
			cur = &flannelItem{list: list}
			items = append(items, cur)
			key = body[8:]
		case list != "" && cur != nil && strings.HasPrefix(body, "        ") && len(body) > 8:
			if c := body[8]; c != ' ' && c != '-' {
				key = body[8:]
			}
		default:
			list, cur = "", nil
		}
		switch t := strings.TrimSpace(body); {
		case strings.Contains(t, "--iface"):
			return nil, fmt.Errorf("flannel manifest line %d already sets an interface", i+1)
		case t == "- --kube-subnet-mgr":
			subnets++
			if cur != nil {
				cur.subnet = append(cur.subnet, i)
			}
		case strings.HasPrefix(t, `"Network":`):
			network++
			if t != `"Network": "10.244.0.0/16",` {
				return nil, fmt.Errorf("flannel pod network is %s, want 10.244.0.0/16", t)
			}
		}
		if cur != nil && strings.HasPrefix(key, "name: ") {
			cur.names = append(cur.names, i)
		}
		if cur != nil && strings.HasPrefix(key, "image: ") {
			cur.images = append(cur.images, i)
		}
	}
	if subnets != 1 || network != 1 {
		return nil, fmt.Errorf("flannel manifest has %d --kube-subnet-mgr and %d Network lines, want one each", subnets, network)
	}
	seen := map[string][]string{}
	for _, it := range items {
		if len(it.names) != 1 || len(it.images) != 1 {
			return nil, fmt.Errorf("a flannel %s item has %d names and %d images, want one each", it.list, len(it.names), len(it.images))
		}
		name := strings.TrimSpace(strings.SplitN(lines[it.names[0]], "name: ", 2)[1])
		if !slices.Contains(flannelContainers[it.list], name) {
			return nil, fmt.Errorf("flannel %s has an unexpected container %s", it.list, name)
		}
		seen[it.list] = append(seen[it.list], name)
		ref, ok := digests[name]
		tagged, _, pinned := strings.Cut(ref, "@sha256:")
		img := lines[it.images[0]]
		at := strings.Index(img, "image: ") + len("image: ")
		if !ok || !pinned || strings.TrimSpace(img[at:]) != tagged {
			return nil, fmt.Errorf("flannel container %s has image %s, want %s pinned by digest", name, strings.TrimSpace(img[at:]), tagged)
		}
		lines[it.images[0]] = img[:at] + ref + "\n"
		if name == "kube-flannel" {
			if len(it.subnet) != 1 {
				return nil, errors.New("kube-flannel has no --kube-subnet-mgr argument")
			}
			s := lines[it.subnet[0]]
			lines[it.subnet[0]] = s + s[:strings.Index(s, "- ")] + "- --iface=" + iface + "\n"
		}
	}
	for list, want := range flannelContainers {
		if !slices.Equal(seen[list], want) {
			return nil, fmt.Errorf("flannel %s are %q, want %q", list, seen[list], want)
		}
	}
	return []byte(strings.Join(lines, "")), nil
}

// PatchFlannelPinned checks that manifest is the pinned release manifest and
// patches it with the pinned images and the lab-mgmt interface, mgmt0.
func PatchFlannelPinned(manifest []byte, v Versions) ([]byte, error) {
	if sum := sha256.Sum256(manifest); hex.EncodeToString(sum[:]) != v.FlannelManifestSHA256 {
		return nil, fmt.Errorf("flannel manifest has sha256 %x, want %s", sum, v.FlannelManifestSHA256)
	}
	return PatchFlannel(manifest, "mgmt0", map[string]string{
		"kube-flannel":       v.FlannelImage,
		"install-cni":        v.FlannelImage,
		"install-cni-plugin": v.FlannelCNIImage,
	})
}

// CheckFlannelDaemonSet checks the flannel DaemonSet as the API returns it,
// after the patched manifest was applied: the three containers by name,
// each with its pinned image, and kube-flannel with exactly one --iface,
// the given one.
func CheckFlannelDaemonSet(dsJSON []byte, v Versions, iface string) error {
	type container struct {
		Name, Image string
		Args        []string
	}
	var ds struct {
		Spec struct {
			Template struct {
				Spec struct{ InitContainers, Containers []container }
			}
		}
	}
	if err := json.Unmarshal(dsJSON, &ds); err != nil {
		return fmt.Errorf("flannel DaemonSet: %w", err)
	}
	want := map[string]string{"kube-flannel": v.FlannelImage, "install-cni": v.FlannelImage, "install-cni-plugin": v.FlannelCNIImage}
	pod := ds.Spec.Template.Spec
	for list, cs := range map[string][]container{"initContainers": pod.InitContainers, "containers": pod.Containers} {
		var names []string
		for _, c := range cs {
			names = append(names, c.Name)
			if c.Image != want[c.Name] {
				return fmt.Errorf("flannel container %s runs %s, want %s", c.Name, c.Image, want[c.Name])
			}
			var ifaces []string
			for _, a := range c.Args {
				if strings.HasPrefix(a, "--iface") {
					ifaces = append(ifaces, a)
				}
			}
			if c.Name == "kube-flannel" && !slices.Equal(ifaces, []string{"--iface=" + iface}) {
				return fmt.Errorf("kube-flannel has interface arguments %q, want only --iface=%s", ifaces, iface)
			}
		}
		if !slices.Equal(names, flannelContainers[list]) {
			return fmt.Errorf("flannel %s are %q, want %q", list, names, flannelContainers[list])
		}
	}
	return nil
}
