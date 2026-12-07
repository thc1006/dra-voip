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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func node(name string, labels map[string]string) *corev1.Node {
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels}}
}

// fakeNodes answers node-facts with the JSON of each node's facts.
func fakeNodes(t *testing.T, probe []byte, facts map[string]any) Exec {
	return func(_ context.Context, n string, stdin io.Reader, argv ...string) ([]byte, error) {
		want := []string{"sh", "-c", probeScript, "sh", "node-facts"}
		if !slices.Equal(argv, want) {
			t.Errorf("node %s ran %q, want %q", n, argv, want)
		}
		if got, _ := io.ReadAll(stdin); !bytes.Equal(got, probe) {
			t.Errorf("node %s got %q on stdin, want the probe", n, got)
		}
		switch f := facts[n].(type) {
		case error:
			return nil, f
		case string:
			return []byte(f), nil
		default:
			return json.Marshal(f)
		}
	}
}

func lines(t *testing.T, r Report) []string {
	t.Helper()
	var b strings.Builder
	if err := r.Write(&b); err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
}

var goodHost = HostFacts{NetNSMode: "ioctl"}

func TestPreflightHostItems(t *testing.T) {
	bad := HostFacts{StateDir: "/var/lib/dra-voip has mode 0755, not 0700", PeerPidfd: "proc: SO_PEERPIDFD: protocol not available",
		NetNSMode: "proc", VMGenID: "a VM with no device bound to the vmgenid driver"}
	kc := fake.NewClientset(node("a", nil), node("b", nil))
	probe := []byte("probe binary")
	r, err := Preflight(t.Context(), kc, fakeNodes(t, probe, map[string]any{"a": goodHost, "b": bad}), probe)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"ok   state-dir a", "ok   peer-pidfd a", "ok   netns-ioctl a", "ok   vmgenid a",
		"FAIL state-dir b: /var/lib/dra-voip has mode 0755, not 0700",
		"FAIL peer-pidfd b: proc: SO_PEERPIDFD: protocol not available",
		`warn netns-ioctl b: mode "proc": callers' network namespaces are read from /proc`,
		"warn vmgenid b: a VM with no device bound to the vmgenid driver",
	}
	if got := lines(t, r); !slices.Equal(got, want) {
		t.Errorf("report:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if r.OK() {
		t.Error("OK with failed items")
	}
	if !r[:4].OK() || !append(r[:4:4], r[6:]...).OK() {
		t.Error("not OK with only passes and warnings")
	}
}

func TestPreflightNodeFactsFail(t *testing.T) {
	kc := fake.NewClientset(node("a", nil), node("b", nil), node("c", nil))
	facts := map[string]any{"a": errors.New("podman a: exit status 125"), "b": `{"netnsMode":"ioctl","extra":1}`, "c": goodHost}
	r, err := Preflight(t.Context(), kc, fakeNodes(t, nil, facts), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := lines(t, r)
	if got[0] != "FAIL node-facts a: podman a: exit status 125" || !strings.HasPrefix(got[1], "FAIL node-facts b: node-facts: json: unknown field") ||
		got[2] != "ok   state-dir c" {
		t.Errorf("report:\n%s", strings.Join(got, "\n"))
	}
}
