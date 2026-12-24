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
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"

	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// drains creates, reads and updates RelayDrains; *kube.RelayDrains is one.
type drains interface {
	Create(ctx context.Context, rd *v1alpha1.RelayDrain) (*v1alpha1.RelayDrain, error)
	Get(ctx context.Context, name string) (*v1alpha1.RelayDrain, error)
	Update(ctx context.Context, rd *v1alpha1.RelayDrain) (*v1alpha1.RelayDrain, error)
}

// newDrains connects to the cluster; a seam for tests.
var newDrains = func(kubeconfig string) (kubernetes.Interface, drains, error) {
	cfg, err := kube.RESTConfig(kubeconfig)
	if err != nil {
		return nil, nil, err
	}
	kc, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, nil, err
	}
	d, err := kube.NewRelayDrains(cfg)
	return kc, d, err
}

// drainTarget parses the flags of a RelayDrain subcommand and returns the
// target with the relay Pod's UID, and the clients.
func drainTarget(ctx context.Context, name string, args []string) (v1alpha1.DrainTarget, kubernetes.Interface, drains, error) {
	var t v1alpha1.DrainTarget
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	relay := f.String("relay", "", optional)
	f.StringVar(&t.Node, "node", "", optional)
	kubeconfig := f.String("kubeconfig", "", optional)
	if err := parse(f, args); err != nil {
		return t, nil, nil, err
	}
	ns, pod, _ := strings.Cut(*relay, "/")
	switch {
	case (*relay == "") == (t.Node == ""):
		return t, nil, nil, usageError{errors.New("give one of -relay and -node")}
	case *relay != "" && (ns == "" || pod == ""):
		return t, nil, nil, usageError{fmt.Errorf("-relay %q is not NAMESPACE/NAME", *relay)}
	}
	kc, c, err := newDrains(*kubeconfig)
	if err != nil || *relay == "" {
		return t, kc, c, err
	}
	// dra-voip-admin lists Pods and does not get them.
	l, err := kc.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return t, nil, nil, err
	}
	i := slices.IndexFunc(l.Items, func(p corev1.Pod) bool { return p.Name == pod })
	if i < 0 {
		return t, nil, nil, fmt.Errorf("no Pod %s in namespace %s", pod, ns)
	}
	t.Relay = v1alpha1.RelayRef{Namespace: ns, Name: pod, UID: string(l.Items[i].UID)}
	return t, kc, c, nil
}

// printDrain prints the target and the conditions of rd.
func printDrain(w io.Writer, rd *v1alpha1.RelayDrain) error {
	t := rd.Spec.Target
	target := fmt.Sprintf("relay %s/%s of UID %s", t.Relay.Namespace, t.Relay.Name, t.Relay.UID)
	if t.Node != "" {
		target = "the relays on node " + t.Node
	}
	if _, err := fmt.Fprintf(w, "RelayDrain %s asks to drain %s\n", rd.Name, target); err != nil {
		return err
	}
	for _, c := range rd.Status.Conditions {
		if _, err := fmt.Fprintf(w, "  %s %s %s: %s\n", c.Type, c.Status, c.Reason, c.Message); err != nil {
			return err
		}
	}
	return nil
}

func drain(ctx context.Context, args []string, stdout io.Writer) error {
	t, kc, c, err := drainTarget(ctx, "drain", args)
	if err != nil {
		return err
	}
	review, err := kc.AuthenticationV1().SelfSubjectReviews().Create(ctx, &authv1.SelfSubjectReview{}, metav1.CreateOptions{})
	if err != nil {
		return err
	}
	name := v1alpha1.RelayDrainName(t)
	rd, err := c.Create(ctx, &v1alpha1.RelayDrain{ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1alpha1.RelayDrainSpec{Target: t, Requester: review.Status.UserInfo.Username}})
	if apierrors.IsAlreadyExists(err) {
		rd, err = c.Get(ctx, name)
	}
	if err != nil {
		return err
	}
	return printDrain(stdout, rd)
}

// updateDrain applies change to the spec of the RelayDrain that drain
// created for the target in args, and prints the request.
func updateDrain(ctx context.Context, name string, args []string, stdout io.Writer, change func(*v1alpha1.RelayDrainSpec)) error {
	t, _, c, err := drainTarget(ctx, name, args)
	if err != nil {
		return err
	}
	var rd *v1alpha1.RelayDrain
	// voip-controller writes the status, which changes the resourceVersion.
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		got, err := c.Get(ctx, v1alpha1.RelayDrainName(t))
		if err != nil {
			return err
		}
		change(&got.Spec)
		rd, err = c.Update(ctx, got)
		return err
	})
	if apierrors.IsNotFound(err) {
		return errors.New("no RelayDrain asks to drain this target: run drain first")
	}
	if err != nil {
		return err
	}
	return printDrain(stdout, rd)
}

func endCalls(ctx context.Context, args []string, stdout io.Writer) error {
	return updateDrain(ctx, "end-calls", args, stdout, func(s *v1alpha1.RelayDrainSpec) { s.EndCalls++ })
}

func forceStop(ctx context.Context, args []string, stdout io.Writer) error {
	return updateDrain(ctx, "force-stop", args, stdout, func(s *v1alpha1.RelayDrainSpec) { s.Force = true })
}
