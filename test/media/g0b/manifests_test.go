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
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const testRunID = "20261207T090000Z-ab12"

// field reads a dotted path of keys and list indexes from decoded JSON.
func field(t *testing.T, doc []byte, path string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(doc, &v); err != nil {
		t.Fatal(err)
	}
	for k := range strings.SplitSeq(path, ".") {
		switch n := v.(type) {
		case map[string]any:
			v = n[k]
		case []any:
			var i int
			if _, err := fmt.Sscan(k, &i); err != nil || i >= len(n) {
				t.Fatalf("%s: no index %s", path, k)
			}
			v = n[i]
		default:
			t.Fatalf("%s: nothing at %s", path, k)
		}
	}
	return v
}

func strs(v any) []string {
	var s []string
	for _, x := range v.([]any) {
		s = append(s, x.(string))
	}
	return s
}

func TestRelayPod(t *testing.T) {
	tp := topology.G0b()
	for _, tc := range []struct{ relay, node string }{{"relay-1", "worker-a"}, {"relay-2", "worker-b"}} {
		i := slices.IndexFunc(tp.Relays, func(r topology.Relay) bool { return r.Name == tc.relay })
		r := tp.Relays[i]
		doc, err := RelayPod(tp, lab.G0b(), r, testRunID, relayArgs(tp, r, setup{}))
		if err != nil {
			t.Fatal(err)
		}
		for path, want := range map[string]any{
			"apiVersion": "v1", "kind": "Pod",
			"metadata.name": tc.relay, "metadata.namespace": "dravoip-g0b",
			"spec.nodeName": tc.node, "spec.hostNetwork": true, "spec.restartPolicy": "Never",
			"spec.containers.0.image": g0a.RTPengineImage, "spec.containers.0.imagePullPolicy": "Never",
			"spec.containers.0.securityContext.runAsUser":                float64(0),
			"spec.containers.0.securityContext.runAsGroup":               float64(0),
			"spec.containers.0.securityContext.allowPrivilegeEscalation": false,
			"spec.containers.0.livenessProbe":                            nil,
		} {
			if got := field(t, doc, path); got != want {
				t.Errorf("%s: %s = %v, want %v", tc.relay, path, got, want)
			}
		}
		var p struct {
			Metadata struct{ Labels map[string]string }
		}
		if err := json.Unmarshal(doc, &p); err != nil || p.Metadata.Labels[RunKey] != testRunID || len(p.Metadata.Labels) != 1 {
			t.Errorf("%s: labels %v, %v; want only %s=%s", tc.relay, p.Metadata.Labels, err, RunKey, testRunID)
		}
		want := append(g0a.RelayArgs(r), "--scheduling=fifo", "--priority=20")
		if got := strs(field(t, doc, "spec.containers.0.command")); !slices.Equal(got, want) {
			t.Errorf("%s: command %q, want %q", tc.relay, got, want)
		}
		caps := field(t, doc, "spec.containers.0.securityContext.capabilities")
		if drop, add := strs(caps.(map[string]any)["drop"]), strs(caps.(map[string]any)["add"]); !slices.Equal(drop, []string{"ALL"}) || !slices.Equal(add, []string{"SYS_NICE"}) {
			t.Errorf("%s: capabilities drop %q, add %q; want ALL dropped and SYS_NICE added", tc.relay, drop, add)
		}
	}
	cmd := strs(field(t, must(RelayPod(tp, lab.G0b(), tp.Relays[0], testRunID, relayArgs(tp, tp.Relays[0], setup{}))), "spec.containers.0.command"))
	for _, want := range []string{"--interface=10.77.0.11!10.77.0.11", "--listen-ng=10.77.0.11:25001"} {
		if !slices.Contains(cmd, want) {
			t.Errorf("relay-1 command %q lacks %s", cmd, want)
		}
	}
	// A wrong advertised IP: relay-1 alone advertises TEST-NET-1.
	for _, it := range []baseline.Item{{CaseID: "M20", Variant: "wrong-advertised-ip"}, {CaseID: "T6", Variant: "wrong-ip-no-auto-rec"}} {
		su, err := setupOf(&Item{Item: it}, tp, m01)
		if err != nil {
			t.Fatalf("%s %s: %v", it.CaseID, it.Variant, err)
		}
		for _, r := range tp.Relays {
			adv := slices.Contains(relayArgs(tp, r, su), "--interface="+r.IP.String()+"!192.0.2.1")
			if adv != (r.Name == "relay-1") || !su.marks || su.noAutoRec != (it.CaseID == "T6") || su.tool != "injector" {
				t.Errorf("%s %s, %s: advertises 192.0.2.1 %v; setup %+v", it.CaseID, it.Variant, r.Name, adv, su)
			}
		}
	}
}

func TestRelayPodRefuses(t *testing.T) {
	tp := topology.G0b()
	moved := tp.Relays[0]
	moved.IP = tp.Relays[1].IP
	for name, call := range map[string]func() ([]byte, error){
		"bad run ID":      func() ([]byte, error) { return RelayPod(tp, lab.G0b(), tp.Relays[0], "r1", nil) },
		"not in topology": func() ([]byte, error) { return RelayPod(tp, lab.G0b(), moved, testRunID, nil) },
		"not on its VM":   func() ([]byte, error) { return RelayPod(withRelay(tp, moved), lab.G0b(), moved, testRunID, nil) },
		"topology of G0a": func() ([]byte, error) {
			return RelayPod(topology.G0a(), lab.G0b(), topology.G0a().Relays[0], testRunID, nil)
		},
		"path in the run ID": func() ([]byte, error) { return RelayPod(tp, lab.G0b(), tp.Relays[0], "../"+testRunID, nil) },
	} {
		if doc, err := call(); err == nil {
			t.Errorf("%s: accepted:\n%s", name, doc)
		}
	}
}

func withRelay(t topology.Topology, r topology.Relay) topology.Topology {
	t.Relays = []topology.Relay{r, t.Relays[1]}
	return t
}

func must(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}

func TestKamailioStaticPod(t *testing.T) {
	doc, err := KamailioStaticPod(testRunID)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]any{
		"apiVersion": "v1", "kind": "Pod",
		"metadata.name": "kamailio", "metadata.namespace": "kube-system", "metadata.labels": nil,
		"spec.hostNetwork": true, "spec.restartPolicy": "Never", "spec.nodeName": nil,
		"spec.containers.0.image": kamailiocfg.Image, "spec.containers.0.imagePullPolicy": "Never",
		"spec.containers.0.workingDir":               "/cfg",
		"spec.containers.0.command":                  nil,
		"spec.containers.0.volumeMounts.0.name":      "cfg",
		"spec.containers.0.volumeMounts.0.mountPath": "/cfg",
		"spec.containers.0.volumeMounts.0.readOnly":  true,
		"spec.volumes.0.name":                        "cfg",
		"spec.volumes.0.hostPath.path":               "/var/lib/dravoip/kamailio/" + testRunID,
		"spec.volumes.0.hostPath.type":               "Directory",
	} {
		if got := field(t, doc, path); got != want {
			t.Errorf("%s = %v, want %v", path, got, want)
		}
	}
	var p struct {
		Metadata struct{ Annotations map[string]string }
	}
	if err := json.Unmarshal(doc, &p); err != nil || p.Metadata.Annotations[RunKey] != testRunID || len(p.Metadata.Annotations) != 1 {
		t.Errorf("annotations %v, %v; want only %s=%s", p.Metadata.Annotations, err, RunKey, testRunID)
	}
	if got := strs(field(t, doc, "spec.containers.0.args")); !slices.Equal(got, g0a.KamailioArgs(false)) {
		t.Errorf("args %q, want %q", got, g0a.KamailioArgs(false))
	}
	if _, err := KamailioStaticPod("x/../y"); err == nil {
		t.Error("KamailioStaticPod took a bad run ID")
	}
}
