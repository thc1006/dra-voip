//go:build e2e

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

package g1

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// clusterName is the kind cluster of the G1 cases, one at a time.
var clusterName = kindCluster()

// cluster is a kind cluster of hack/kind/cluster.sh with the chart
// installed. Workers are its two workers, the first one first.
type cluster struct {
	root, dir string
	runtime   string // podman or docker, as CONTAINER_RUNTIME names
	workers   []string
	manifests string        // the EndpointOwnerships, applied by the case
	images    []string      // the chart's images, as the nodes pull them by digest
	records   []ImageRecord // their build records
	tests     []string      // the images a case built and loaded, the same way
}

// command runs a program from the repository root and returns its stdout.
func command(root, name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, stderr.Bytes())
	}
	return out, nil
}

// Exec runs a command in the container of node.
func (c *cluster) Exec(node string, args ...string) ([]byte, error) {
	return command(c.root, c.runtime, append([]string{"exec", node}, args...)...)
}

// Helm runs hack/fetch-helm.sh's helm on the cluster, in the chart's
// namespace.
func (c *cluster) Helm(args ...string) ([]byte, error) {
	dir, err := command(c.root, "hack/fetch-helm.sh")
	if err != nil {
		return nil, err
	}
	return command(c.root, filepath.Join(strings.TrimSpace(string(dir)), "v4.3.3", "helm"),
		append(args, "--kubeconfig", filepath.Join(c.dir, "kubeconfig"), "--namespace", "dra-voip-system")...)
}

// Kubectl runs kubectl on the cluster and returns its stdout.
func (c *cluster) Kubectl(args ...string) ([]byte, error) {
	return command(c.root, "kubectl", append([]string{"--kubeconfig", filepath.Join(c.dir, "kubeconfig")}, args...)...)
}

// AddRelay creates a Relay that asks for relay name in ns, on the
// comma-separated nodes if any, and returns it as created.
func (c *cluster) AddRelay(t *testing.T, ns, name, nodes string) ([]byte, error) {
	spec := map[string]any{}
	if nodes != "" {
		spec["nodeNames"] = strings.Split(nodes, ",")
	}
	b, err := json.Marshal(map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": "Relay",
		"metadata": map[string]any{"name": name, "namespace": ns}, "spec": spec})
	if err != nil {
		return nil, err
	}
	file := filepath.Join(t.TempDir(), name+".json")
	if err := os.WriteFile(file, b, 0o644); err != nil {
		return nil, err
	}
	return c.Kubectl("create", "-o", "json", "-f", file)
}

// Get decodes the object kubectl gets with args into v.
func (c *cluster) Get(v any, args ...string) error {
	b, err := c.Kubectl(append([]string{"get", "-o", "json"}, args...)...)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// images builds the images the chart takes where _output/images does not
// record them for HEAD or the runtime's image is not the record's, as
// hack/demo/demo.sh does, and returns their records in the order of the
// chart's values.
func images(t *testing.T, root string) []ImageRecord {
	// make test runs the package without -env; a cluster test it does not
	// skip stops here before any build.
	if *env != "kind" {
		t.Fatalf("needs -env=kind, not %q", *env)
	}
	if _, err := command(root, "git", "diff", "--quiet", "HEAD"); err != nil {
		t.Fatal("the images build from HEAD; commit or stash the changes first")
	}
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	node := cmp.Or(os.Getenv("KIND_NODE_IMAGE_RECORD"), filepath.Join(root, "_output", "kind-node", "node-image.json"))
	if _, err := os.Stat(node); err != nil {
		if _, err := command(root, "hack/kind/build-node-image.sh", filepath.Dir(node)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("KIND_NODE_IMAGE_RECORD", node)
	head, err := command(root, "git", "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	var out []ImageRecord
	for _, name := range []string{"dra-voip-node", "voip-controller", "voip-relay", "rtpengine"} {
		var rec ImageRecord
		b, _ := os.ReadFile(filepath.Join(root, "_output", "images", name+".json"))
		_ = json.Unmarshal(b, &rec)
		// A Go image is of HEAD; RTPengine's is pinned.
		image := g0a.RTPengineImage
		if name != "rtpengine" {
			image = rec.Image
		}
		id, _ := command(root, rt.Name, "image", "inspect", "--format", "{{.Id}}", image)
		// docker prints sha256: before an ID; a record may lack it.
		got := strings.TrimPrefix(strings.TrimSpace(string(id)), "sha256:")
		built := got != "" && got == strings.TrimPrefix(rec.ImageID, "sha256:")
		if name != "rtpengine" && rec.Upstream.Commit != strings.TrimSpace(string(head)) {
			built = false
		}
		if !built {
			if _, err := command(root, "hack/build-images.sh", name); err != nil {
				t.Fatal(err)
			}
			b, _ = os.ReadFile(filepath.Join(root, "_output", "images", name+".json"))
			if err := json.Unmarshal(b, &rec); err != nil {
				t.Fatal(err)
			}
		}
		out = append(out, rec)
	}
	return out
}

// checkImage fails when the runtime's image under rec's name is not rec's,
// as after another run built it again, or either ID is empty.
func checkImage(root, runtime string, rec ImageRecord) error {
	id, err := command(root, runtime, "image", "inspect", "--format", "{{.Id}}", rec.Image)
	if err != nil {
		return err
	}
	// docker prints sha256: before an ID; a record may lack it.
	got := strings.TrimPrefix(strings.TrimSpace(string(id)), "sha256:")
	if got == "" || got != strings.TrimPrefix(rec.ImageID, "sha256:") {
		return fmt.Errorf("%s is image %q, not its record's %q", rec.Image, got, rec.ImageID)
	}
	return nil
}

// loadImages checks the images of recs with checkImage, loads them with
// cluster.sh load and returns their digests.
func loadImages(root, runtime string, recs []ImageRecord) ([]string, error) {
	args := []string{"load", clusterName}
	for _, rec := range recs {
		if err := checkImage(root, runtime, rec); err != nil {
			return nil, err
		}
		args = append(args, rec.Image)
	}
	out, err := command(root, "hack/kind/cluster.sh", args...)
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(out)), nil
}

// newCluster creates the cluster in dir, loads the images of recs,
// installs the nft rules and the chart, and deletes the cluster when t
// ends.
func newCluster(t *testing.T, root, dir string, recs []ImageRecord) *cluster {
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	c := &cluster{root: root, dir: dir, runtime: rt.Name, workers: []string{clusterName + "-worker", clusterName + "-worker2"}, records: recs}
	if _, err := command(root, "hack/kind/cluster.sh", "create", clusterName, dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := command(root, "hack/kind/cluster.sh", "delete", clusterName, dir); err != nil {
			t.Error(err)
		}
	})
	digests, err := loadImages(root, rt.Name, recs)
	if err != nil {
		t.Fatal(err)
	}
	c.images = digests
	var ips, uuids []string
	for _, w := range c.workers {
		ip, err := command(root, c.runtime, "inspect", "--format", fmt.Sprintf("{{(index .NetworkSettings.Networks %q).IPAddress}}", clusterName), w)
		if err != nil {
			t.Fatal(err)
		}
		uuid, err := c.Kubectl("get", "node", w, "-o", "jsonpath={.status.nodeInfo.systemUUID}")
		if err != nil {
			t.Fatal(err)
		}
		ips, uuids = append(ips, strings.TrimSpace(string(ip))), append(uuids, string(uuid))
	}
	eo, err := command(root, "go", "run", "./hack/demo/manifests", "-seed", fmt.Sprint(*inventorySeed), "-node", strings.Join(c.workers, ","),
		"-ip", strings.Join(ips, ","), "-machine-uuid", strings.Join(uuids, ","))
	if err != nil {
		t.Fatal(err)
	}
	c.manifests = filepath.Join(dir, "manifests.yaml")
	if err := os.WriteFile(c.manifests, eo, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, w := range c.workers {
		if _, err := command(root, "hack/kind/nft.sh", w, c.manifests); err != nil {
			t.Fatal(err)
		}
	}
	for _, ns := range []string{"voip-ns1", "voip-ns2"} {
		if _, err := c.Kubectl("create", "namespace", ns); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.Helm("install", "dra-voip", "deployments/helm/dra-voip", "--create-namespace", "--wait", "--timeout", "5m",
		"--set", "witness.source=none", "--set", "managedNamespaces={voip-ns1,voip-ns2}",
		"--set", "images.node="+digests[0], "--set", "images.controller="+digests[1],
		"--set", "relay.image="+digests[2], "--set", "relay.rtpengineImage="+digests[3]); err != nil {
		t.Fatal(err)
	}
	return c
}

// waitFor calls ok until it returns true, for at most d, and returns how
// long that took. Between calls it sleeps an eighth of the time waited so
// far, at least 500 ms and at most 2 s.
func waitFor(d time.Duration, ok func() bool) (time.Duration, bool) {
	start := time.Now()
	for !ok() {
		waited := time.Since(start)
		if waited > d {
			return waited, false
		}
		time.Sleep(min(max(waited/8, 500*time.Millisecond), 2*time.Second)) //nolint:forbidigo // poll interval
	}
	return time.Since(start), true
}

// Snapshot is the objects of every case at one step, for the evidence.
func (c *cluster) Snapshot() ([]byte, error) {
	return c.Kubectl("get", "-A", "-o", "json",
		"pods,resourceclaims,events,resourceslices,endpointownerships,relayepochs,blockquarantines,nodes,configmaps")
}

// watch is kubectl get --watch of some objects, written to file.
type watch struct {
	cmd  *exec.Cmd
	file string
	done chan struct{}
}

// Watch starts a watch of the objects that args select and waits until
// it lists one, so that it covers what comes after.
func (c *cluster) Watch(file string, args ...string) (*watch, error) {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return nil, err
	}
	f, err := os.Create(file)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command("kubectl", append([]string{"--kubeconfig", filepath.Join(c.dir, "kubeconfig"), "get", "--watch",
		"--output-watch-events", "-o", "json"}, args...)...)
	cmd.Stdout = f
	if err := cmd.Start(); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	w := &watch{cmd: cmd, file: file, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		_ = f.Close()
		close(w.done)
	}()
	if _, ok := waitFor(30*time.Second, func() bool { st, err := os.Stat(file); return err == nil && st.Size() > 0 }); !ok {
		w.Stop()
		return nil, fmt.Errorf("kubectl get --watch %s listed nothing in 30 s", strings.Join(args, " "))
	}
	return w, nil
}

// Stop ends the watch and reports whether it ran until then.
func (w *watch) Stop() bool {
	select {
	case <-w.done:
		return false
	default:
	}
	_ = w.cmd.Process.Kill()
	<-w.done
	return true
}

// objects decodes the objects of a watch file, in the order it got them.
func objects[T any](file string) ([]T, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []T
	for d := json.NewDecoder(f); ; {
		var e struct{ Object T }
		if err := d.Decode(&e); errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return out, err
		}
		out = append(out, e.Object)
	}
}
