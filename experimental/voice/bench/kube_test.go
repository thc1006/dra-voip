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
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	nodeclient "k8s.io/client-go/kubernetes/typed/node/v1"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
)

func labConfig() config {
	return config{Mode: "cluster", AllowPods: true, Context: "lab", Image: "registry.invalid/voice@sha256:" + strings.Repeat("a", 64),
		Namespace: "voice-lab", Node: "lab-1", GVisor: "gvisor=runsc", VM: "kata-fc=kata-fc", Timeout: 1500 * time.Millisecond}
}

func TestCheckClusterFlags(t *testing.T) {
	if err := checkClusterFlags(labConfig()); err != nil {
		t.Error(err)
	}
	for name, change := range map[string]func(*config){
		"Pods not allowed":  func(c *config) { c.AllowPods = false },
		"no context":        func(c *config) { c.Context = "" },
		"no node":           func(c *config) { c.Node = "" },
		"worker of local":   func(c *config) { c.Worker = "x" },
		"default namespace": func(c *config) { c.Namespace = "default" },
		"kube-system":       func(c *config) { c.Namespace = "kube-system" },
		"image by tag":      func(c *config) { c.Image = "registry.invalid/voice:v1" },
		"no handler":        func(c *config) { c.VM = "kata-fc" },
		"one class twice":   func(c *config) { c.VM = "gvisor=kata-fc" },
		"one handler twice": func(c *config) { c.VM = "kata-fc=runsc" },
	} {
		c := labConfig()
		change(&c)
		if checkClusterFlags(c) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// server is the part of an API server that a probe uses, with one Pod and
// the one fault bad.
type server struct {
	t       *testing.T
	bad     string
	stop    context.CancelFunc // of the probe, which two of the faults call
	mu      sync.Mutex
	pod     *corev1.Pod
	deletes int
}

func (s *server) node() *corev1.Node {
	n := &corev1.Node{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Node"}, ObjectMeta: metav1.ObjectMeta{UID: "node", Name: "lab-1"}}
	n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
	n.Status.NodeInfo = corev1.NodeSystemInfo{BootID: "boot", OperatingSystem: "linux"}
	n.Status.RuntimeHandlers = []corev1.NodeRuntimeHandler{{Name: "runsc"}, {Name: "kata-fc"}}
	switch s.bad {
	case "node without the handler":
		n.Status.RuntimeHandlers = n.Status.RuntimeHandlers[:1]
	case "node not ready":
		n.Status.Conditions = nil
	case "node restarted":
		n.Status.NodeInfo.BootID = "boot 2"
	}
	return n
}

func (s *server) class(name string) *nodev1.RuntimeClass {
	rc := &nodev1.RuntimeClass{TypeMeta: metav1.TypeMeta{APIVersion: "node.k8s.io/v1", Kind: "RuntimeClass"},
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: "rc", ResourceVersion: "1"}, Handler: name}
	if name == "gvisor" && s.bad != "other handler" {
		rc.Handler = "runsc"
	}
	if s.bad == "class for other nodes" {
		rc.Scheduling = &nodev1.Scheduling{NodeSelector: map[string]string{"sandbox": "yes"}}
	}
	return rc
}

func (s *server) create(r *http.Request) *corev1.Pod {
	s.pod = &corev1.Pod{}
	if err := json.NewDecoder(r.Body).Decode(s.pod); err != nil {
		s.t.Error(err)
	}
	s.pod.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"}
	s.pod.Name, s.pod.UID, s.pod.ResourceVersion = "voice-bench-0", "first", "42"
	switch s.bad {
	case "other class":
		s.pod.Spec.RuntimeClassName = nil
	case "other environment":
		s.pod.Spec.Containers[0].Env[0].Value = "8"
	case "other limits":
		delete(s.pod.Spec.Containers[0].Resources.Limits, corev1.ResourceCPU)
	}
	return s.pod
}

// end is the Pod as the watch shows it at its end.
func (s *server) end(r *http.Request) *corev1.Pod {
	q := r.URL.Query()
	if q.Get("resourceVersion") != "42" || q.Get("fieldSelector") != "metadata.name=voice-bench-0" {
		s.t.Errorf("watch of %s", r.URL.RawQuery)
	}
	done := corev1.ContainerStateTerminated{}
	s.pod.Spec.NodeName, s.pod.Status.Phase = "lab-1", corev1.PodSucceeded
	switch s.bad {
	case "other node":
		s.pod.Spec.NodeName = "lab-2"
	case "failed pod":
		s.pod.Status.Phase = corev1.PodFailed
	case "exit status":
		done.ExitCode = 1
	}
	s.pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "probe", ImageID: "image", State: corev1.ContainerState{Terminated: &done}}}
	return s.pod
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	const pods, pod = "/api/v1/namespaces/voice-lab/pods", "/api/v1/namespaces/voice-lab/pods/voice-bench-0"
	w.Header().Set("Content-Type", "application/json")
	var answer any
	switch dir, name := path.Split(r.URL.Path); {
	case r.URL.Path == "/api/v1/nodes/lab-1":
		answer = s.node()
	case dir == "/apis/node.k8s.io/v1/runtimeclasses/":
		answer = s.class(name)
	case r.Method == http.MethodPost && r.URL.Path == pods:
		answer = s.create(r)
		if s.bad == "interrupted create" {
			s.stop()
			select {
			case <-r.Context().Done():
			case <-time.After(100 * time.Millisecond): // as it should be
			}
		}
	case r.URL.Path == pods && s.bad == "watch ends":
		return
	case r.URL.Path == pods && s.bad == "pod hangs":
		s.stop()
		<-r.Context().Done()
		return
	case r.URL.Path == pods:
		answer = map[string]any{"type": "MODIFIED", "object": s.end(r)}
	case r.URL.Path == pod+"/log":
		out := probeOutput
		if s.bad == "other log" {
			out = "{}"
		}
		_, _ = w.Write([]byte(out))
		if s.bad == "replaced" {
			s.pod.UID = "second"
		}
		return
	case r.Method == http.MethodDelete && r.URL.Path == pod:
		var opts metav1.DeleteOptions
		if err := json.NewDecoder(r.Body).Decode(&opts); err != nil || opts.Preconditions == nil || ptr.Deref(opts.Preconditions.UID, "") != "first" {
			s.t.Errorf("delete with %+v, %v, want the UID of the Pod", opts, err)
		}
		s.deletes++
		if s.bad == "delete refused" || s.pod.UID != "first" {
			http.Error(w, "conflict", http.StatusConflict)
			return
		}
		answer = s.pod
	case r.Method == http.MethodGet && r.URL.Path == pod && s.deletes == 0:
		answer = s.pod
	default:
		http.Error(w, "gone", http.StatusNotFound)
		return
	}
	if err := json.NewEncoder(w).Encode(answer); err != nil {
		s.t.Error(err)
	}
}

func startCluster(t *testing.T, bad string) (*cluster, *server) {
	s := &server{t: t, bad: bad}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	cfg := &rest.Config{Host: srv.URL, QPS: -1, ContentConfig: rest.ContentConfig{ContentType: "application/json", AcceptContentTypes: "application/json"}}
	core, err := coreclient.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	node, err := nodeclient.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c := labConfig()
	return &cluster{c: c, nodes: core.Nodes(), classes: node.RuntimeClasses(), pods: core.Pods(c.Namespace)}, s
}

func TestInspect(t *testing.T) {
	k, s := startCluster(t, "")
	var err error
	if k.before, err = k.inspect(t.Context()); err != nil || k.before.GVisor.Handler != "runsc" || !k.before.HandlersReported {
		t.Fatalf("inspect() = %+v, %v", k.before, err)
	}
	if err := k.check(t.Context()); err != nil {
		t.Error(err)
	}
	s.bad = "node restarted"
	if err := k.check(t.Context()); err == nil {
		t.Error("check() missed a restart of the node")
	}
	for _, bad := range []string{"node without the handler", "node not ready", "other handler", "class for other nodes"} {
		k, _ := startCluster(t, bad)
		if env, err := k.inspect(t.Context()); err == nil {
			t.Errorf("%s: inspect() = %+v", bad, env)
		}
	}
}

func TestPodProbe(t *testing.T) {
	for _, tc := range []struct {
		bad   string
		abort bool
	}{
		{"", false}, {"other log", false}, {"exit status", false}, {"failed pod", false}, {"watch ends", false}, {"pod hangs", false}, {"interrupted create", false},
		{"other class", true}, {"other environment", true}, {"other limits", true}, {"other node", true}, {"replaced", true}, {"delete refused", true},
	} {
		t.Run(tc.bad, func(t *testing.T) {
			k, s := startCluster(t, tc.bad)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			s.stop = cancel
			row := sample{trial: trial{"gvisor", 1}}
			err := k.probe(ctx, &row)
			if _, stop := errors.AsType[abort](err); (err == nil) != (tc.bad == "") || stop != tc.abort {
				t.Errorf("probe() = %v, abort %v, want abort %v", err, stop, tc.abort)
			}
			if tc.bad == "" && (row.ImageID != "image" || row.UID != "first" || row.TerminalNS <= 0 || row.ElapsedNS < row.TerminalNS) {
				t.Errorf("sample %+v", row)
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.deletes != 1 {
				t.Errorf("%d deletes of the pod, want 1", s.deletes)
			}
		})
	}
}

func TestPod(t *testing.T) {
	k := cluster{c: labConfig()}
	for arm, class := range map[string]string{"default": "", "gvisor": "gvisor", "vm": "kata-fc"} {
		p := k.pod(arm)
		if got := ptr.Deref(p.Spec.RuntimeClassName, ""); got != class {
			t.Errorf("runtime class of %s is %q, want %q", arm, got, class)
		}
		c := p.Spec.Containers[0].SecurityContext
		if ptr.Deref(p.Spec.AutomountServiceAccountToken, true) || p.Spec.HostNetwork || !ptr.Deref(p.Spec.SecurityContext.RunAsNonRoot, false) ||
			ptr.Deref(c.AllowPrivilegeEscalation, true) || !ptr.Deref(c.ReadOnlyRootFilesystem, false) {
			t.Errorf("the Pod of %s has rights it does not need: %+v", arm, p.Spec)
		}
		if *p.Spec.ActiveDeadlineSeconds != 2 {
			t.Errorf("deadline of %d s for a timeout of 1.5 s, want 2", *p.Spec.ActiveDeadlineSeconds)
		}
	}
	a, b := k.pod("default"), k.pod("gvisor")
	b.Spec.RuntimeClassName = nil
	if err := checkSpec(a, b); err != nil {
		t.Errorf("the arms differ by more than the runtime class: %v", err)
	}
}
