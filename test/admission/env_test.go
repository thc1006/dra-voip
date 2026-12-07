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

// Package admission runs the admission policies against a real
// kube-apiserver and etcd on loopback, without nodes or controllers.
package admission

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// kubeVersion is the release hack/fetch-control-plane.sh fetches.
const kubeVersion = "v1.37.3"

// env is a kube-apiserver with its own etcd, with RBAC authorization.
type env struct {
	url         string
	admin, anon *http.Client
}

// client sends requests to the env's kube-apiserver with the given header.
type client struct {
	url    string
	http   *http.Client
	header http.Header
}

// controlPlaneDir returns the directory holding kube-apiserver and etcd. It
// skips the test without them, or fails it when CI is true.
func controlPlaneDir(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("DRAVOIP_CONTROL_PLANE")
	if dir == "" {
		dir = filepath.Join("..", "..", "_output", "control-plane")
	}
	for _, name := range []string{"kube-apiserver", "etcd"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			msg := fmt.Sprintf("no %s in %s: run hack/fetch-control-plane.sh [DIR] and set DRAVOIP_CONTROL_PLANE=DIR", name, dir)
			if os.Getenv("CI") == "true" {
				t.Fatal(msg)
			}
			t.Skip(msg)
		}
	}
	return dir
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

// start runs bin until the test ends, with its output in dir, and returns a
// channel closed when it exits.
func start(t *testing.T, dir, bin string, args ...string) <-chan struct{} {
	t.Helper()
	log := filepath.Join(dir, filepath.Base(bin)+".log")
	f, err := os.Create(log)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = f, f
	cmd.Env = append(os.Environ(), "GOMAXPROCS=2", "GOMEMLIMIT=512MiB")
	cmd.SysProcAttr = childAttr()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
		if t.Failed() {
			b, _ := os.ReadFile(log)
			t.Logf("%s, last 4 KiB of its output:\n%s", bin, b[max(0, len(b)-4096):])
		}
	})
	return done
}

// startEnv starts etcd and kube-apiserver on free loopback ports and waits
// until the apiserver is ready.
func startEnv(t *testing.T) *env {
	t.Helper()
	bin := controlPlaneDir(t)
	dir := t.TempDir()
	admin, anon := writePKI(t, dir)
	etcdURL := fmt.Sprintf("http://127.0.0.1:%d", freePort(t))
	peerURL := fmt.Sprintf("http://127.0.0.1:%d", freePort(t))
	port := freePort(t)
	etcd := start(t, dir, filepath.Join(bin, "etcd"), "--data-dir="+filepath.Join(dir, "etcd"),
		"--listen-client-urls="+etcdURL, "--advertise-client-urls="+etcdURL,
		"--listen-peer-urls="+peerURL, "--initial-advertise-peer-urls="+peerURL,
		"--initial-cluster=default="+peerURL, "--log-level=warn")
	f := func(name string) string { return filepath.Join(dir, name) }
	api := start(t, dir, filepath.Join(bin, "kube-apiserver"), "--etcd-servers="+etcdURL,
		"--bind-address=127.0.0.1", "--advertise-address=127.0.0.1", fmt.Sprintf("--secure-port=%d", port),
		"--cert-dir="+dir, "--tls-cert-file="+f("serving.crt"), "--tls-private-key-file="+f("serving.key"),
		"--client-ca-file="+f("ca.crt"), "--authorization-mode=RBAC", "--endpoint-reconciler-type=none",
		"--service-cluster-ip-range=10.0.0.0/24", "--allow-privileged=true",
		"--service-account-issuer=https://kubernetes.default.svc",
		"--service-account-key-file="+f("sa.key"), "--service-account-signing-key-file="+f("sa.key"))
	e := &env{
		url:   fmt.Sprintf("https://127.0.0.1:%d", port),
		admin: &http.Client{Transport: &http.Transport{TLSClientConfig: admin}, Timeout: 30 * time.Second},
		anon:  &http.Client{Transport: &http.Transport{TLSClientConfig: anon}, Timeout: 30 * time.Second},
	}
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		select {
		case <-etcd:
			t.Fatal("etcd exited")
		case <-api:
			t.Fatal("kube-apiserver exited")
		default:
		}
		code, body := e.Admin().Do(t, http.MethodGet, "/readyz", nil)
		if code == http.StatusOK {
			return e
		}
		if time.Now().After(deadline) {
			t.Fatalf("kube-apiserver not ready after 90s: %d %s", code, body)
		}
	}
}

// Admin returns a client authenticated as a member of system:masters.
func (e *env) Admin() *client { return &client{url: e.url, http: e.admin} }

// Anonymous returns a client without credentials.
func (e *env) Anonymous() *client { return &client{url: e.url, http: e.anon} }

// Do sends body, if not nil, as JSON and returns the status code and the
// response body; a transport error counts as code 0.
func (c *client) Do(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, c.url+path, r)
	if err != nil {
		t.Fatal(err)
	}
	req.Header = c.header.Clone()
	if req.Header == nil {
		req.Header = http.Header{}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, []byte(err.Error())
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, b
}

func TestEnvStarts(t *testing.T) {
	e := startEnv(t)
	code, body := e.Admin().Do(t, http.MethodGet, "/version", nil)
	var v struct {
		GitVersion string `json:"gitVersion"`
	}
	if err := json.Unmarshal(body, &v); code != http.StatusOK || err != nil || v.GitVersion != kubeVersion {
		t.Fatalf("GET /version: %d %s, want %s", code, body, kubeVersion)
	}
	if code, body := e.Admin().Do(t, http.MethodGet, "/api/v1/namespaces", nil); code != http.StatusOK {
		t.Errorf("admin lists namespaces: %d %s", code, body)
	}
	// Privileged containers are allowed, as on kubeadm and kind clusters.
	labels := map[string]any{"app": "x"}
	ds := map[string]any{"apiVersion": "apps/v1", "kind": "DaemonSet", "metadata": map[string]any{"name": "x"},
		"spec": map[string]any{"selector": map[string]any{"matchLabels": labels}, "template": map[string]any{
			"metadata": map[string]any{"labels": labels},
			"spec": map[string]any{"containers": []any{map[string]any{
				"name": "x", "image": "x", "securityContext": map[string]any{"privileged": true},
			}}},
		}}}
	if code, body := e.Admin().Do(t, http.MethodPost, "/apis/apps/v1/namespaces/default/daemonsets?dryRun=All", ds); code != http.StatusCreated {
		t.Errorf("privileged DaemonSet: %d %s", code, body)
	}
	// Anonymous requests reach RBAC, which allows them nothing here.
	if code, body := e.Anonymous().Do(t, http.MethodGet, "/api/v1/namespaces", nil); code != http.StatusForbidden {
		t.Errorf("anonymous lists namespaces: %d %s, want 403", code, body)
	}
}
