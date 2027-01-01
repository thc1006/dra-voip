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

package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/watch"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	nodeclient "k8s.io/client-go/kubernetes/typed/node/v1"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/utils/ptr"
)

// environment is what the Pods of a run share.
type environment struct {
	NodeUID, BootID, Kernel, Kubelet, CRI string
	HandlersReported                      bool // the node lists its handlers
	GVisor, VM                            classInfo
}

type classInfo struct{ Name, Handler, UID, ResourceVersion, Overhead string }

// cluster runs each probe as a Pod.
type cluster struct {
	c       config
	before  environment
	nodes   coreclient.NodeInterface
	classes nodeclient.RuntimeClassInterface
	pods    coreclient.PodInterface
}

var digestImage = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/-]*(:[0-9]+/[a-zA-Z0-9._/-]+)?@sha256:[a-f0-9]{64}$`)

func checkClusterFlags(c config) error {
	if !c.AllowPods {
		return errors.New("cluster mode creates Pods and needs -allow-pods")
	}
	if c.Worker != "" || c.Context == "" || len(validation.IsDNS1123Subdomain(c.Node)) != 0 {
		return errors.New("cluster mode needs -context and -node, and no -worker")
	}
	if len(validation.IsDNS1123Label(c.Namespace)) != 0 || c.Namespace == "default" || strings.HasPrefix(c.Namespace, "kube-") {
		return errors.New("cluster mode needs a -namespace of its own")
	}
	if !digestImage.MatchString(c.Image) {
		return errors.New("-image has no sha256 digest")
	}
	var names, handlers []string
	for _, pair := range []string{c.GVisor, c.VM} {
		name, handler, _ := strings.Cut(pair, "=")
		if len(validation.IsDNS1123Subdomain(name))+len(validation.IsDNS1123Label(handler)) != 0 {
			return fmt.Errorf("%q is not RuntimeClass=handler", pair)
		}
		names, handlers = append(names, name), append(handlers, handler)
	}
	if names[0] == names[1] || handlers[0] == handlers[1] {
		return errors.New("-gvisor and -vm are the same class or handler")
	}
	return nil
}

func newCluster(c config) (*cluster, error) {
	if err := checkClusterFlags(c); err != nil {
		return nil, err
	}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(),
		&clientcmd.ConfigOverrides{CurrentContext: c.Context}).ClientConfig()
	if err != nil {
		return nil, err
	}
	cfg.QPS, cfg.Burst = 20, 20 // the default limits would slow down a probe
	core, err := coreclient.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	node, err := nodeclient.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &cluster{c: c, nodes: core.Nodes(), classes: node.RuntimeClasses(), pods: core.Pods(c.Namespace)}, nil
}

func (k *cluster) check(ctx context.Context) error {
	after, err := k.inspect(ctx)
	if err == nil && after != k.before {
		err = errors.New("the node or a RuntimeClass changed during the run")
	}
	return err
}

func (k *cluster) inspect(ctx context.Context) (environment, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	node, err := k.nodes.Get(ctx, k.c.Node, metav1.GetOptions{})
	if err != nil {
		return environment{}, err
	}
	host := node.Status.NodeInfo
	ready := slices.ContainsFunc(node.Status.Conditions, func(c corev1.NodeCondition) bool {
		return c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue
	})
	if !ready || node.Spec.Unschedulable || host.OperatingSystem != "linux" || host.BootID == "" {
		return environment{}, errors.New("need a ready Linux node that takes Pods and has a boot ID")
	}
	env := environment{NodeUID: string(node.UID), BootID: host.BootID, Kernel: host.KernelVersion, Kubelet: host.KubeletVersion,
		CRI: host.ContainerRuntimeVersion, HandlersReported: len(node.Status.RuntimeHandlers) > 0}
	if env.GVisor, err = k.class(ctx, node, k.c.GVisor); err != nil {
		return environment{}, err
	}
	env.VM, err = k.class(ctx, node, k.c.VM)
	return env, err
}

// class reads a RuntimeClass and checks that node can run its Pods.
func (k *cluster) class(ctx context.Context, node *corev1.Node, pair string) (classInfo, error) {
	name, handler, _ := strings.Cut(pair, "=")
	rc, err := k.classes.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return classInfo{}, err
	}
	if rc.Handler != handler {
		return classInfo{}, fmt.Errorf("runtime class %s has the handler %s, want %s", name, rc.Handler, handler)
	}
	known := node.Status.RuntimeHandlers
	if len(known) > 0 && !slices.ContainsFunc(known, func(h corev1.NodeRuntimeHandler) bool { return h.Name == handler }) {
		return classInfo{}, fmt.Errorf("the node has no handler %s", handler)
	}
	if rc.Scheduling != nil {
		for key, value := range rc.Scheduling.NodeSelector {
			if label, ok := node.Labels[key]; !ok || label != value {
				return classInfo{}, fmt.Errorf("runtime class %s does not select the node", name)
			}
		}
	}
	return classInfo{name, handler, string(rc.UID), rc.ResourceVersion, fmt.Sprint(rc.Overhead)}, nil
}

func (k *cluster) pod(arm string) *corev1.Pod {
	limits := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("250m"), corev1.ResourceMemory: resource.MustParse("64Mi")}
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "voice-bench-", Namespace: k.c.Namespace, Labels: map[string]string{"app.kubernetes.io/name": "voice-bench"}},
		Spec: corev1.PodSpec{
			RestartPolicy:                corev1.RestartPolicyNever,
			ActiveDeadlineSeconds:        new(int64((k.c.Timeout + time.Second - 1) / time.Second)),
			AutomountServiceAccountToken: new(false),
			EnableServiceLinks:           new(false),
			Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchFields: []corev1.NodeSelectorRequirement{
					{Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{k.c.Node}},
				}}},
			}}},
			SecurityContext: &corev1.PodSecurityContext{RunAsNonRoot: new(true), RunAsUser: new(int64(65532)),
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
			Containers: []corev1.Container{{
				Name: "probe", Image: k.c.Image, ImagePullPolicy: corev1.PullNever, Command: []string{"/voice-worker"}, Args: []string{"-probe"},
				Env: []corev1.EnvVar{{Name: "GOMAXPROCS", Value: "1"}},
				SecurityContext: &corev1.SecurityContext{ReadOnlyRootFilesystem: new(true), AllowPrivilegeEscalation: new(false),
					Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}},
				Resources: corev1.ResourceRequirements{Requests: limits, Limits: limits},
			}},
		},
	}
	pair := map[string]string{"gvisor": k.c.GVisor, "vm": k.c.VM}[arm]
	if name, _, ok := strings.Cut(pair, "="); ok {
		p.Spec.RuntimeClassName = &name
	}
	return p
}

// checkSpec fails if admission changed what the arms are compared by.
func checkSpec(got, want *corev1.Pod) error {
	p := got.Spec
	if ptr.Deref(p.RuntimeClassName, "") != ptr.Deref(want.Spec.RuntimeClassName, "") {
		return errors.New("the pod has another runtime class")
	}
	if p.RestartPolicy != corev1.RestartPolicyNever || len(p.Containers) != 1 || len(p.InitContainers)+len(p.EphemeralContainers) != 0 ||
		ptr.Deref(p.AutomountServiceAccountToken, true) {
		return errors.New("the pod has other containers, a restart policy or a token")
	}
	c, w := p.Containers[0], want.Spec.Containers[0]
	if c.Name != w.Name || c.Image != w.Image || c.ImagePullPolicy != w.ImagePullPolicy ||
		!slices.Equal(c.Command, w.Command) || !slices.Equal(c.Args, w.Args) || !slices.Equal(c.Env, w.Env) || len(c.EnvFrom) != 0 {
		return errors.New("the container of the pod changed")
	}
	for _, r := range []corev1.ResourceList{c.Resources.Limits, c.Resources.Requests} {
		if len(r) != 2 || r.Cpu().Cmp(*w.Resources.Limits.Cpu()) != 0 || r.Memory().Cmp(*w.Resources.Limits.Memory()) != 0 {
			return errors.New("the resources of the pod changed")
		}
	}
	return nil
}

// probe runs one Pod from its creation to its log and deletes it.
func (k *cluster) probe(ctx context.Context, s *sample) (err error) {
	want := k.pod(s.Arm)
	start := time.Now()
	// An interrupt must not lose the answer with the name of the pod.
	createCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	p, err := k.pods.Create(createCtx, want, metav1.CreateOptions{})
	cancel()
	if err != nil {
		return abort{fmt.Errorf("create a pod, which may exist all the same, with the label app.kubernetes.io/name=voice-bench: %w", err)}
	}
	s.Pod, s.UID = p.Name, string(p.UID)
	defer func() {
		if e := k.remove(ctx, p); e != nil {
			err = errors.Join(err, abort{e})
		}
	}()
	if err := checkSpec(p, want); err != nil {
		return abort{err}
	}
	done, err := k.wait(ctx, p, s)
	if err != nil {
		return err
	}
	s.TerminalNS = time.Since(start).Nanoseconds()
	if err := checkSpec(done, want); err != nil {
		return abort{err}
	}
	out, err := k.pods.GetLogs(p.Name, &corev1.PodLogOptions{Container: "probe", LimitBytes: new(int64(4096))}).DoRaw(ctx)
	s.ElapsedNS = time.Since(start).Nanoseconds()
	if err != nil {
		return err
	}
	status := done.Status.ContainerStatuses
	if len(status) != 1 || status[0].RestartCount != 0 || status[0].State.Terminated == nil || status[0].State.Terminated.ExitCode != 0 || status[0].ImageID == "" {
		return errors.New("the pod succeeded without a clean end of its one container")
	}
	s.ImageID = status[0].ImageID
	// The log is read by name only.
	latest, err := k.pods.Get(ctx, p.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if latest.UID != p.UID {
		return abort{errors.New("another pod took the name during the log read")}
	}
	return checkProbe(out)
}

// wait watches p until it succeeded.
func (k *cluster) wait(ctx context.Context, p *corev1.Pod, s *sample) (*corev1.Pod, error) {
	w, err := k.pods.Watch(ctx, metav1.ListOptions{FieldSelector: fields.OneTermEqualSelector("metadata.name", p.Name).String(), ResourceVersion: p.ResourceVersion})
	if err != nil {
		return nil, err
	}
	defer w.Stop()
	for {
		var ev watch.Event
		var ok bool
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case ev, ok = <-w.ResultChan():
		}
		switch {
		case !ok:
			return nil, errors.New("the watch ended before the pod")
		case ev.Type == watch.Error:
			return nil, apierrors.FromObject(ev.Object)
		}
		got, ok := ev.Object.(*corev1.Pod)
		if !ok || got.UID != p.UID || ev.Type == watch.Deleted {
			return nil, abort{errors.New("the pod went away or was replaced")}
		}
		s.LastPhase = string(got.Status.Phase)
		if got.Spec.NodeName != "" && got.Spec.NodeName != k.c.Node {
			return nil, abort{fmt.Errorf("the pod is on node %s", got.Spec.NodeName)}
		}
		switch got.Status.Phase {
		case corev1.PodFailed:
			return nil, fmt.Errorf("the pod failed: %s", got.Status.Reason)
		case corev1.PodSucceeded:
			return got, nil
		}
	}
}

// remove deletes p, by its UID since its name may have gone to another Pod,
// and waits until it is gone. It goes on when ctx ends.
func (k *cluster) remove(ctx context.Context, p *corev1.Pod) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	err := k.pods.Delete(ctx, p.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &p.UID}})
	if err == nil {
		err = wait.PollUntilContextCancel(ctx, 200*time.Millisecond, true, func(ctx context.Context) (bool, error) {
			got, err := k.pods.Get(ctx, p.Name, metav1.GetOptions{})
			if err == nil && got.UID != p.UID {
				return true, nil
			}
			if apierrors.IsNotFound(err) {
				return true, nil
			}
			return false, err
		})
	}
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete pod %s: %w", p.Name, err)
	}
	return nil
}
