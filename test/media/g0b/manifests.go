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
	"regexp"
	"slices"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// RunKey is the label that holds the run ID.
const RunKey = "dravoip.io/run"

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
	Name      string            `json:"name"`
	Namespace string            `json:"namespace"`
	Labels    map[string]string `json:"labels,omitempty"`
}

type podSpec struct {
	NodeName      string      `json:"nodeName,omitempty"`
	HostNetwork   bool        `json:"hostNetwork"`
	RestartPolicy string      `json:"restartPolicy"`
	Containers    []container `json:"containers"`
}

type container struct {
	Name            string           `json:"name"`
	Image           string           `json:"image"`
	ImagePullPolicy string           `json:"imagePullPolicy"`
	Command         []string         `json:"command,omitempty"`
	SecurityContext *securityContext `json:"securityContext,omitempty"`
}

type securityContext struct {
	RunAsUser                int  `json:"runAsUser"`
	RunAsGroup               int  `json:"runAsGroup"`
	AllowPrivilegeEscalation bool `json:"allowPrivilegeEscalation"`
}

// RelayPod returns relay r of t as a bare Pod for run runID, on the node of
// the VM that holds r's address. With no liveness probe, a relay that hangs
// shows in the call, not in a restart.
func RelayPod(t topology.Topology, l lab.Lab, r topology.Relay, runID string) ([]byte, error) {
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
				Name: "rtpengine", Image: g0a.RTPengineImage, ImagePullPolicy: "Never", Command: g0a.RelayArgs(r),
				SecurityContext: &securityContext{RunAsUser: runUser, RunAsGroup: runUser},
			}},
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
