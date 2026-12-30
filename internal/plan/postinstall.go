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

package plan

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/thc1006/dra-voip/internal/controller"
)

// notCheckedAfter are the postinstall-check items of the G1 design not
// written yet; until they are, postinstall-check fails. The node checks
// its state directory at its start and is not Ready when it differs.
const notCheckedAfter = "the node's O_DIRECT and RENAME_EXCHANGE trials of its state directory, " +
	"its Pod log directory check"

// PostinstallCheck runs the checks of a cluster after dra-voip is installed
// or upgraded and before it is used: the node items of Preflight, with TCP
// 127.0.0.1:9440 held by dra-voip-node and the state directory left to it,
// every dra-voip-node of the DaemonSet and a voip-controller Ready,
// one --witness-source for these two, and the relay ledger of each managed
// namespace.
func PostinstallCheck(ctx context.Context, kc kubernetes.Interface, rs Records, ex Exec, probe []byte, inv *Inventory) (Report, error) {
	r, err := checkNodes(ctx, kc, rs, ex, probe, inv, true)
	if err != nil {
		return nil, err
	}
	pods, err := kc.CoreV1().Pods("").List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/part-of=dra-voip"})
	if err != nil {
		return nil, err
	}
	ds, err := kc.AppsV1().DaemonSets("").List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=dra-voip-node"})
	if err != nil {
		return nil, err
	}
	err = errors.New("no DaemonSet dra-voip-node")
	if len(ds.Items) == 1 {
		s := ds.Items[0].Status
		err = nil
		if s.DesiredNumberScheduled == 0 || s.NumberReady != s.DesiredNumberScheduled || s.UpdatedNumberScheduled != s.DesiredNumberScheduled {
			err = fmt.Errorf("%d of %d Pods Ready, %d updated", s.NumberReady, s.DesiredNumberScheduled, s.UpdatedNumberScheduled)
		}
	}
	r.add("node-ready", "cluster", err)
	controllers := 0
	sources := map[string][]string{}
	var missing []string
	for _, p := range pods.Items {
		name := p.Labels["app.kubernetes.io/name"]
		if name == "dra-voip-node" && !ready(p) {
			r.add("node-ready", p.Spec.NodeName, fmt.Errorf("its Pod %s is not Ready", p.Name))
		}
		if name == "voip-controller" && ready(p) {
			controllers++
		}
		// The Kamailio Pod takes no --witness-source.
		if name != "dra-voip-node" && name != "voip-controller" {
			continue
		}
		v, ok := WitnessSource(p)
		switch {
		case !ok:
			missing = append(missing, p.Name)
		case !slices.Contains(sources[v], name):
			sources[v] = append(sources[v], name)
		}
	}
	err = nil
	if controllers == 0 {
		err = errors.New("no voip-controller Pod is Ready")
	}
	r.add("controller-ready", "cluster", err)
	err = nil
	switch {
	case len(missing) > 0:
		err = fmt.Errorf("no --witness-source in %s", strings.Join(missing, ", "))
	case len(sources) != 1:
		err = fmt.Errorf("--witness-source differs: %v", sources)
	}
	r.add("witness-source", "cluster", err)
	if len(ds.Items) == 1 {
		namespaces, _ := podArg(ds.Items[0].Spec.Template.Spec, "--managed-namespaces")
		for ns := range strings.SplitSeq(namespaces, ",") {
			if ns != "" {
				r.add("ledger", ns, controller.CheckLedger(ctx, kc, ns))
			}
		}
	}
	r.add("not-checked", "cluster", errors.New(notCheckedAfter))
	return r, nil
}

// WitnessSource returns the first --witness-source of p's containers.
func WitnessSource(p corev1.Pod) (string, bool) { return podArg(p.Spec, "--witness-source") }

// podArg returns the value of the first flag name of s's containers, as
// NAME=VALUE or NAME VALUE.
func podArg(s corev1.PodSpec, name string) (string, bool) {
	for _, c := range s.Containers {
		for i, a := range c.Args {
			if v, ok := strings.CutPrefix(a, name+"="); ok {
				return v, true
			}
			if a == name && i+1 < len(c.Args) {
				return c.Args[i+1], true
			}
		}
	}
	return "", false
}

func ready(p corev1.Pod) bool {
	return slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
	})
}
