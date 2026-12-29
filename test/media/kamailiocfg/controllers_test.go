//go:build g0a && linux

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

package kamailiocfg_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"k8s.io/client-go/rest"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/internal/kube"
)

// cluster is the kube-apiserver of TestServe in test/admission, and a
// voip-controller to run on it.
type cluster struct {
	URL  string
	Args []string
	bin  string
}

// startCluster builds voip-controller and starts the cluster, whose set 7
// has member.
func startCluster(t *testing.T, member string) *cluster {
	t.Helper()
	dir, root := t.TempDir(), filepath.Join("..", "..", "..")
	c := &cluster{bin: filepath.Join(dir, "voip-controller")}
	tests := filepath.Join(dir, "admission.test")
	for _, args := range [][]string{{"build", "-o", c.bin, "./cmd/voip-controller"}, {"test", "-c", "-o", tests, "./test/admission"}} {
		cmd := exec.CommandContext(t.Context(), "go", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %q: %v\n%s", args, err, out)
		}
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	cmd := exec.Command(tests, "-test.run=^TestServe$", "-test.v")
	cmd.Dir = filepath.Join(root, "test", "admission")
	cmd.Env = append(os.Environ(), "DRAVOIP_SERVE_MEMBER="+member)
	cmd.ExtraFiles = []*os.File{w}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	stop := sync.OnceValue(func() error { _ = stdin.Close(); return cmd.Wait() })
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Errorf("TestServe: %v\n%s", err, &out)
		}
	})
	if err := json.NewDecoder(r).Decode(c); err != nil {
		if stop() == nil && strings.Contains(out.String(), "--- SKIP: TestServe") {
			t.Skipf("no kube-apiserver:\n%s", &out)
		}
		t.Fatalf("TestServe serves nothing: %v", err)
	}
	return c
}

// controllerProcess is a running voip-controller.
type controllerProcess struct {
	*os.Process
	log    string     // the file of its log
	exited chan error // its Wait
}

// controller starts a voip-controller as Pod name.
func (c *cluster) controller(t *testing.T, name string) *controllerProcess {
	t.Helper()
	dir := t.TempDir()
	p := &controllerProcess{log: filepath.Join(dir, "log"), exited: make(chan error, 1)}
	kubeconfig := filepath.Join(dir, "kubeconfig")
	err := os.WriteFile(kubeconfig, fmt.Appendf(nil, `{"apiVersion": "v1", "kind": "Config", "current-context": "c",
"clusters": [{"name": "c", "cluster": {"server": %q}}], "contexts": [{"name": "c", "context": {"cluster": "c", "user": "c"}}],
"users": [{"name": "c", "user": {"as": "system:serviceaccount:dra-voip-system:voip-controller", "as-groups": ["system:serviceaccounts"]}}]}`, c.URL), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(p.log)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	// Two processes cannot share the health port of one address.
	args := slices.DeleteFunc(slices.Clone(c.Args), func(a string) bool { return strings.HasPrefix(a, "--health-port=") })
	cmd := exec.Command(c.bin, append(args, "--kubeconfig="+kubeconfig)...)
	cmd.Env = append(os.Environ(), "POD_NAME="+name, "POD_NAMESPACE=dra-voip-system", "POD_IP=127.0.0.1")
	cmd.Stderr = log
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p.Process = cmd.Process
	go func() { p.exited <- cmd.Wait(); close(p.exited) }()
	t.Cleanup(func() {
		_ = p.Kill()
		if err := <-p.exited; t.Failed() {
			t.Logf("%s ended with %v, its log:\n%s", name, err, logged(p.log))
		}
	})
	return p
}

// logged returns what the file log holds.
func logged(log string) string {
	b, _ := os.ReadFile(log)
	return string(b)
}

// runExecutor runs the executor of k on the cluster until t ends.
func (c *cluster) runExecutor(t *testing.T, k *g2, db executor.Database) {
	t.Helper()
	cfg := &rest.Config{Host: c.URL, QPS: 50, Burst: 100, Impersonate: rest.ImpersonationConfig{
		UserName: "system:serviceaccount:kamailio:voip-kamailio-executor", Groups: []string{"system:serviceaccounts"}}}
	terms, err := kube.NewControlTerms(cfg)
	if err != nil {
		t.Fatal(err)
	}
	sets, err := kube.NewSetAuthorities(cfg)
	if err != nil {
		t.Fatal(err)
	}
	epochs, err := kube.NewRelayEpochs(cfg)
	if err != nil {
		t.Fatal(err)
	}
	eo, err := kube.NewEO(cfg)
	if err != nil {
		t.Fatal(err)
	}
	e, err := executor.Open(t.TempDir(), &binrpc.Socket{Path: filepath.Join(k.ctl, "kamailio_ctl")}, db,
		executor.Kube{Term: "kamailio-0", ControlTerms: terms, SetAuthorities: sets, RelayEpochs: epochs,
			EndpointOwnerships: eo, Warn: event, Note: event})
	if err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() { _ = e.Run(t.Context(), nil, slog.New(slog.NewTextHandler(log, nil))) })
	t.Cleanup(func() {
		wg.Wait()
		_ = e.Close()
		_ = log.Close()
		if t.Failed() {
			t.Logf("log of the executor:\n%s", logged(log.Name()))
		}
	})
}
