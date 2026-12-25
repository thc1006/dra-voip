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
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// kubeVersion is the release hack/fetch-control-plane.sh fetches.
const kubeVersion = "v1.38.0"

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

// freePorts returns n distinct loopback ports that were free.
func freePorts(t *testing.T, n int) []int {
	t.Helper()
	var ports []int
	for range n {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		// Open until all are picked, so that the ports differ.
		defer func() { _ = l.Close() }()
		ports = append(ports, l.Addr().(*net.TCPAddr).Port)
	}
	return ports
}

// envPorts picks etcd's client and peer ports and kube-apiserver's port.
var envPorts = func(t *testing.T) []int { return freePorts(t, 3) }

// errPortTaken is the error of a process that exited because another one
// bound its port first.
var errPortTaken = errors.New("port taken")

// start runs bin until the test ends or the returned stop is called, with
// its output in dir, and returns a channel closed when it exits.
func start(t *testing.T, dir, bin string, args ...string) (<-chan struct{}, func()) {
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
	stop := func() {
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	}
	t.Cleanup(func() {
		stop()
		if t.Failed() {
			b, _ := os.ReadFile(log)
			t.Logf("%s, last 4 KiB of its output:\n%s", bin, b[max(0, len(b)-4096):])
		}
	})
	return done, stop
}

// startEnv starts etcd and kube-apiserver on free loopback ports, with
// apiArgs added to the apiserver's flags, and waits until it is ready.
// Another process can bind a port between its pick and its use, so a start
// that fails on that is tried again on new ports, three times in all.
func startEnv(t *testing.T, apiArgs ...string) *env {
	t.Helper()
	bin := controlPlaneDir(t)
	dir := t.TempDir()
	admin, anon := writePKI(t, dir)
	for try := 1; ; try++ {
		e, err := startOnce(t, bin, dir, admin, anon, envPorts(t), apiArgs...)
		if err == nil {
			return e
		}
		if !errors.Is(err, errPortTaken) || try == 3 {
			t.Fatal(err)
		}
		t.Logf("%v; starting again on new ports, try %d of 3", err, try+1)
	}
}

// readyWait returns how long kube-apiserver has to get ready: s, the value
// of DRAVOIP_APISERVER_WAIT, in seconds, or 180 s if it is empty.
func readyWait(s string) (time.Duration, error) {
	if s == "" {
		return 180 * time.Second, nil
	}
	n, err := strconv.ParseUint(s, 10, 16)
	if err != nil {
		return 0, fmt.Errorf("DRAVOIP_APISERVER_WAIT must be a number of seconds, 65535 at most, not %q", s)
	}
	return time.Duration(n) * time.Second, nil
}

// notReady returns the failed checks in body, a reply of /readyz, or body
// if it lists none.
func notReady(body string) string {
	var failed []string
	for line := range strings.Lines(body) {
		if check, ok := strings.CutPrefix(line, "[-]"); ok {
			failed = append(failed, strings.TrimSpace(check))
		}
	}
	if failed == nil {
		return body
	}
	return strings.Join(failed, "; ")
}

// startOnce runs etcd and kube-apiserver from bin on ports, with the PKI in
// dir, and waits until the apiserver is ready. If either exits first, it
// stops the other and returns why.
func startOnce(t *testing.T, bin, dir string, admin, anon *tls.Config, ports []int, apiArgs ...string) (*env, error) {
	t.Helper()
	wait, err := readyWait(os.Getenv("DRAVOIP_APISERVER_WAIT"))
	if err != nil {
		return nil, err
	}
	run := t.TempDir()
	etcdURL := fmt.Sprintf("http://127.0.0.1:%d", ports[0])
	peerURL := fmt.Sprintf("http://127.0.0.1:%d", ports[1])
	port := ports[2]
	etcd, stopEtcd := start(t, run, filepath.Join(bin, "etcd"), "--data-dir="+filepath.Join(run, "etcd"),
		"--listen-client-urls="+etcdURL, "--advertise-client-urls="+etcdURL,
		"--listen-peer-urls="+peerURL, "--initial-advertise-peer-urls="+peerURL,
		"--initial-cluster=default="+peerURL, "--log-level=warn",
		// The data goes with the test. On a slow disk the syncs of a write can
		// take longer than etcd's request timeout, and a create fails.
		"--unsafe-no-fsync")
	f := func(name string) string { return filepath.Join(dir, name) }
	api, stopAPI := start(t, run, filepath.Join(bin, "kube-apiserver"), append([]string{"--etcd-servers=" + etcdURL,
		"--bind-address=127.0.0.1", "--advertise-address=127.0.0.1", fmt.Sprintf("--secure-port=%d", port),
		"--cert-dir=" + dir, "--tls-cert-file=" + f("serving.crt"), "--tls-private-key-file=" + f("serving.key"),
		"--client-ca-file=" + f("ca.crt"), "--authorization-mode=RBAC", "--endpoint-reconciler-type=none",
		"--service-cluster-ip-range=10.0.0.0/24", "--allow-privileged=true",
		// The beta versions are off by default, but a cluster may serve them;
		// the policies must hold for them too.
		"--runtime-config=resource.k8s.io/v1beta2=true",
		// Without them the API drops the fields that two rules deny.
		"--feature-gates=GenericWorkload=true,DRAOptionalNodeOperations=true",
		"--service-account-issuer=https://kubernetes.default.svc",
		"--service-account-key-file=" + f("sa.key"), "--service-account-signing-key-file=" + f("sa.key")}, apiArgs...)...)
	e := &env{
		url:   fmt.Sprintf("https://127.0.0.1:%d", port),
		admin: &http.Client{Transport: &http.Transport{TLSClientConfig: admin}, Timeout: 30 * time.Second},
		anon:  &http.Client{Transport: &http.Transport{TLSClientConfig: anon}, Timeout: 30 * time.Second},
	}
	for deadline := time.Now().Add(wait); ; time.Sleep(200 * time.Millisecond) {
		select {
		case <-etcd:
			stopAPI()
			return nil, exited(run, "etcd")
		case <-api:
			stopEtcd()
			return nil, exited(run, "kube-apiserver")
		default:
		}
		code, body := e.Admin().Do(t, http.MethodGet, "/readyz", nil)
		if code == http.StatusOK {
			return e, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("kube-apiserver not ready after %s (DRAVOIP_APISERVER_WAIT sets the wait): %d %s", wait, code, notReady(string(body)))
		}
	}
}

// exited returns the error of name, which exited first, from the output in
// dir. Both logs count: when etcd loses its port, kube-apiserver exits too.
func exited(dir, name string) error {
	for _, log := range []string{"etcd.log", "kube-apiserver.log"} {
		b, _ := os.ReadFile(filepath.Join(dir, log))
		if bytes.Contains(b, []byte("address already in use")) {
			return fmt.Errorf("%s exited: %w in %s", name, errPortTaken, log)
		}
	}
	return fmt.Errorf("%s exited", name)
}

// Admin returns a client authenticated as a member of system:masters.
func (e *env) Admin() *client { return &client{url: e.url, http: e.admin} }

// Anonymous returns a client without credentials.
func (e *env) Anonymous() *client { return &client{url: e.url, http: e.anon} }

// As returns a client that the admin uses to impersonate user with groups
// and extra. Extra keys are percent-encoded, as kube-apiserver expects.
func (e *env) As(user string, groups []string, extra map[string][]string) *client {
	h := http.Header{"Impersonate-User": {user}}
	for _, g := range groups {
		h.Add("Impersonate-Group", g)
	}
	for k, vs := range extra {
		for _, v := range vs {
			h.Add("Impersonate-Extra-"+url.PathEscape(k), v)
		}
	}
	return &client{url: e.url, http: e.admin, header: h}
}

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
	if method == http.MethodPatch {
		req.Header.Set("Content-Type", "application/merge-patch+json")
	}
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

func TestEnvStartsAgainOnTakenPort(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	pick, picks := envPorts, 0
	t.Cleanup(func() { envPorts = pick })
	// The first start gives etcd a port that l holds.
	envPorts = func(t *testing.T) []int {
		picks++
		p := pick(t)
		if picks == 1 {
			p[0] = l.Addr().(*net.TCPAddr).Port
		}
		return p
	}
	e := startEnv(t)
	if code, body := e.Admin().Do(t, http.MethodGet, "/version", nil); code != http.StatusOK || picks != 2 {
		t.Errorf("GET /version after %d picks of ports: %d %s, want 200 after 2", picks, code, body)
	}
}

func TestExitedAfterEtcdLostPort(t *testing.T) {
	dir := t.TempDir()
	logs := map[string]string{
		"etcd.log":           `{"level":"fatal","msg":"discovery failed","error":"listen tcp 127.0.0.1:41533: bind: address already in use"}`,
		"kube-apiserver.log": `"command failed" err="error creating storage factory: etcd grpc connection not ready: context deadline exceeded"`,
	}
	for name, s := range logs {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := exited(dir, "kube-apiserver"); !errors.Is(err, errPortTaken) {
		t.Errorf("exited(kube-apiserver) = %v, want %v", err, errPortTaken)
	}
}

func TestReadyWait(t *testing.T) {
	for s, want := range map[string]time.Duration{"": 180 * time.Second, "300": 5 * time.Minute} {
		if got, err := readyWait(s); err != nil || got != want {
			t.Errorf("readyWait(%q) = %s, %v; want %s", s, got, err, want)
		}
	}
	for _, s := range []string{"5m", "-1", "99999999"} {
		if got, err := readyWait(s); err == nil {
			t.Errorf("readyWait(%q) = %s, want an error", s, got)
		}
	}
}

func TestNotReady(t *testing.T) {
	for body, want := range map[string]string{
		"[+]ping ok\n[-]etcd failed: reason withheld\n[+]log ok\n[-]poststarthook/rbac/bootstrap-roles failed: reason withheld\nreadyz check failed\n": "etcd failed: reason withheld; poststarthook/rbac/bootstrap-roles failed: reason withheld",
		"connection refused": "connection refused",
	} {
		if got := notReady(body); got != want {
			t.Errorf("notReady(%q) = %q, want %q", body, got, want)
		}
	}
}

func TestAsImpersonates(t *testing.T) {
	e := startEnv(t)
	user := "system:serviceaccount:dra-voip-system:dra-voip-node"
	extra := map[string][]string{"authentication.kubernetes.io/node-name": {"worker-a"}}
	code, body := e.As(user, []string{"system:serviceaccounts"}, extra).Do(t, http.MethodPost,
		"/apis/authentication.k8s.io/v1/selfsubjectreviews",
		map[string]any{"apiVersion": "authentication.k8s.io/v1", "kind": "SelfSubjectReview"})
	var r struct {
		Status struct {
			UserInfo struct {
				Username string              `json:"username"`
				Groups   []string            `json:"groups"`
				Extra    map[string][]string `json:"extra"`
			} `json:"userInfo"`
		} `json:"status"`
	}
	if err := json.Unmarshal(body, &r); code != http.StatusCreated || err != nil {
		t.Fatalf("SelfSubjectReview: %d %s", code, body)
	}
	u := r.Status.UserInfo
	groups := []string{"system:serviceaccounts", "system:authenticated"}
	if u.Username != user || !slices.Equal(u.Groups, groups) || !maps.EqualFunc(u.Extra, extra, slices.Equal) {
		t.Errorf("userInfo %+v, want %s %q %v", u, user, groups, extra)
	}
	// The admin's own groups do not carry over: RBAC grants alice nothing.
	if code, body := e.As("alice", nil, nil).Do(t, http.MethodGet, "/api/v1/namespaces", nil); code != http.StatusForbidden {
		t.Errorf("alice lists namespaces: %d %s, want 403", code, body)
	}
}

func TestPolicyDenies(t *testing.T) {
	e := startEnv(t)
	create := func(path string, obj map[string]any) {
		t.Helper()
		if code, body := e.Admin().Do(t, http.MethodPost, path, obj); code != http.StatusCreated {
			t.Fatalf("POST %s: %d %s", path, code, body)
		}
	}
	api := "/apis/admissionregistration.k8s.io/v1/"
	create("/api/v1/namespaces", map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "h0"}})
	create(api+"validatingadmissionpolicies", map[string]any{
		"apiVersion": "admissionregistration.k8s.io/v1", "kind": "ValidatingAdmissionPolicy",
		"metadata": map[string]any{"name": "h0.dra.voip"},
		"spec": map[string]any{
			"failurePolicy": "Fail",
			"matchConstraints": map[string]any{"resourceRules": []any{map[string]any{
				"apiGroups": []any{""}, "apiVersions": []any{"v1"}, "operations": []any{"CREATE"}, "resources": []any{"configmaps"},
			}}},
			"validations": []any{map[string]any{"expression": "object.metadata.name != 'denied'", "message": "h0 denies this name"}},
		},
	})
	create(api+"validatingadmissionpolicybindings", map[string]any{
		"apiVersion": "admissionregistration.k8s.io/v1", "kind": "ValidatingAdmissionPolicyBinding",
		"metadata": map[string]any{"name": "h0.dra.voip"},
		"spec":     map[string]any{"policyName": "h0.dra.voip", "validationActions": []any{"Deny"}},
	})
	bob := e.As("bob", []string{"system:masters"}, nil)
	configMap := func(name string) map[string]any {
		return map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": name}}
	}
	path := "/api/v1/namespaces/h0/configmaps?dryRun=All"
	// The policy applies once the apiserver has loaded it.
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		code, body := bob.Do(t, http.MethodPost, path, configMap("denied"))
		if code == http.StatusUnprocessableEntity && bytes.Contains(body, []byte("h0 denies this name")) {
			break
		}
		if code != http.StatusCreated || time.Now().After(deadline) {
			t.Fatalf("create denied: %d %s, want 422 from h0.dra.voip", code, body)
		}
	}
	if code, body := bob.Do(t, http.MethodPost, path, configMap("allowed")); code != http.StatusCreated {
		t.Errorf("create allowed: %d %s", code, body)
	}
}
