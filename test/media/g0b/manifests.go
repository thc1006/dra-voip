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

// Package g0b runs the G0a media smoke call on the G0b libvirt lab: the
// relays as bare Pods, Kamailio as a static Pod and the UAs in podman on the
// ua VMs.
package g0b

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// RunKey holds the run ID: a label on each relay Pod, an annotation on the
// Kamailio static Pod.
const RunKey = "dravoip.io/run"

// KamailioDir holds a directory of Kamailio config for each run on cp.
const KamailioDir = "/var/lib/dravoip/kamailio"

// runUser is the user of the pjsua and rtpengine images.
const runUser = 10001

var runIDPattern = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{4}$`)

// checkRunID refuses a run ID that is not g0a.NewRunID's form; it goes into
// paths and names on the VMs.
func checkRunID(id string) error {
	if !runIDPattern.MatchString(id) {
		return fmt.Errorf("run ID %q is not of the form 20060102T150405Z-abcd", id)
	}
	return nil
}

// The Pod fields the G0b manifests use.
type pod struct {
	APIVersion string   `json:"apiVersion"`
	Kind       string   `json:"kind"`
	Metadata   metadata `json:"metadata"`
	Spec       podSpec  `json:"spec"`
}

type metadata struct {
	Name        string            `json:"name"`
	Namespace   string            `json:"namespace"`
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

type podSpec struct {
	NodeName      string      `json:"nodeName,omitempty"`
	HostNetwork   bool        `json:"hostNetwork"`
	RestartPolicy string      `json:"restartPolicy"`
	Containers    []container `json:"containers"`
	Volumes       []volume    `json:"volumes,omitempty"`
}

type container struct {
	Name            string           `json:"name"`
	Image           string           `json:"image"`
	ImagePullPolicy string           `json:"imagePullPolicy"`
	Command         []string         `json:"command,omitempty"`
	Args            []string         `json:"args,omitempty"`
	WorkingDir      string           `json:"workingDir,omitempty"`
	SecurityContext *securityContext `json:"securityContext,omitempty"`
	VolumeMounts    []volumeMount    `json:"volumeMounts,omitempty"`
}

type securityContext struct {
	RunAsUser                int           `json:"runAsUser"`
	RunAsGroup               int           `json:"runAsGroup"`
	AllowPrivilegeEscalation bool          `json:"allowPrivilegeEscalation"`
	Capabilities             *capabilities `json:"capabilities,omitempty"`
}

type capabilities struct {
	Drop []string `json:"drop,omitempty"`
	Add  []string `json:"add,omitempty"`
}

type volumeMount struct {
	Name      string `json:"name"`
	MountPath string `json:"mountPath"`
	ReadOnly  bool   `json:"readOnly"`
}

type volume struct {
	Name     string   `json:"name"`
	HostPath hostPath `json:"hostPath"`
}

type hostPath struct {
	Path string `json:"path"`
	Type string `json:"type"`
}

// RelayPod returns relay r of t as a bare Pod for run runID, on the node of
// the VM that holds r's address. With no liveness probe, a relay that hangs
// shows in the call, not in a restart. rtpengine runs as root with SYS_NICE
// alone, for its --scheduling: Kubernetes gives an added capability to no
// other user.
func RelayPod(t topology.Topology, l lab.Lab, r topology.Relay, runID string, args []string) ([]byte, error) {
	if err := checkRunID(runID); err != nil {
		return nil, err
	}
	if got, err := t.Relay(r.SetID); err != nil || got != r {
		return nil, fmt.Errorf("relay %s (set %d) is not one of the topology's", r.Name, r.SetID)
	}
	vm, err := l.HostOf(r.Name)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(vm.Media, r.IP) {
		return nil, fmt.Errorf("%s has address %v, which lab VM %s does not hold", r.Name, r.IP, vm.Name)
	}
	return marshal(pod{
		APIVersion: "v1", Kind: "Pod",
		Metadata: metadata{Name: r.Name, Namespace: lab.Namespace, Labels: map[string]string{RunKey: runID}},
		Spec: podSpec{
			NodeName: vm.Name, HostNetwork: true, RestartPolicy: "Never",
			Containers: []container{{
				Name: "rtpengine", Image: g0a.RTPengineImage, ImagePullPolicy: "Never", Command: args,
				SecurityContext: &securityContext{Capabilities: &capabilities{Drop: []string{"ALL"}, Add: []string{"SYS_NICE"}}},
			}},
		},
	})
}

// KamailioStaticPod returns the Kamailio static Pod of run runID. A new run
// ID changes the manifest, so kubelet starts a new Kamailio for each run.
func KamailioStaticPod(runID string) ([]byte, error) {
	if err := checkRunID(runID); err != nil {
		return nil, err
	}
	return marshal(pod{
		APIVersion: "v1", Kind: "Pod",
		Metadata: metadata{Name: "kamailio", Namespace: "kube-system", Annotations: map[string]string{RunKey: runID}},
		Spec: podSpec{
			HostNetwork: true, RestartPolicy: "Never",
			Containers: []container{{
				Name: "kamailio", Image: kamailiocfg.Image, ImagePullPolicy: "Never",
				Args: g0a.KamailioArgs(false), WorkingDir: "/cfg",
				VolumeMounts: []volumeMount{{Name: "cfg", MountPath: "/cfg", ReadOnly: true}},
			}},
			Volumes: []volume{{Name: "cfg", HostPath: hostPath{Path: path.Join(KamailioDir, runID), Type: "Directory"}}},
		},
	})
}

// marshal writes v as JSON, which kubelet and kubectl read as YAML too.
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
