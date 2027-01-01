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

package kind

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// The ports of the chart's metrics listeners. dra-voip-node's, on each
// worker's address, lies above the demo blocks' backend ports and below
// the NodePort range.
const (
	NodeMetricsPort       = 29400
	ControllerMetricsPort = 9400
)

// ClusterName is the kind cluster of the e2e cases, one at a time, or with
// DRAVOIP_E2E_PREBUILD=1 the start of their clusters' names.
var ClusterName = kindCluster()

// kindCluster names the kind cluster of the G1 cases: $DRAVOIP_E2E_CLUSTER,
// or dravoip-g1-e2e.
func kindCluster() string {
	return cmp.Or(os.Getenv("DRAVOIP_E2E_CLUSTER"), "dravoip-g1-e2e")
}

// Cluster is a kind cluster of hack/kind/cluster.sh with the chart
// installed. Workers are its two workers, the first one first.
type Cluster struct {
	Root, Dir string
	Name      string
	Runtime   string // podman or docker, as CONTAINER_RUNTIME names
	Workers   []string
	Manifests string        // the EndpointOwnerships, applied by the case
	Images    []string      // the chart's images, as the nodes pull them by digest
	Records   []ImageRecord // their build records
	Tests     []string      // the images a case built and loaded, the same way
}

// Exec runs a command in the container of node.
func (c *Cluster) Exec(node string, args ...string) ([]byte, error) {
	return Command(c.Root, c.Runtime, append([]string{"exec", node}, args...)...)
}

// Helm runs helm on the cluster, in the chart's namespace: the first release
// that c.Root's hack/fetch-helm.sh pins.
func (c *Cluster) Helm(args ...string) ([]byte, error) {
	dir, err := Command(c.Root, "hack/fetch-helm.sh")
	if err != nil {
		return nil, err
	}
	version, err := Command(c.Root, "bash", "-c", `source hack/fetch-helm.sh && echo "${versions[0]}"`)
	if err != nil {
		return nil, err
	}
	return Command(c.Root, filepath.Join(strings.TrimSpace(string(dir)), strings.TrimSpace(string(version)), "helm"),
		append(args, "--kubeconfig", filepath.Join(c.Dir, "kubeconfig"), "--namespace", "dra-voip-system")...)
}

// Kubectl runs kubectl on the cluster and returns its stdout.
func (c *Cluster) Kubectl(args ...string) ([]byte, error) {
	return Command(c.Root, "kubectl", append([]string{"--kubeconfig", filepath.Join(c.Dir, "kubeconfig")}, args...)...)
}

// AddRelay creates a Relay that asks for relay name in ns, on the
// comma-separated nodes if any, and returns it as created.
func (c *Cluster) AddRelay(t *testing.T, ns, name, nodes string) ([]byte, error) {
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
func (c *Cluster) Get(v any, args ...string) error {
	b, err := c.Kubectl(append([]string{"get", "-o", "json"}, args...)...)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// Images builds, in one run, the images the chart takes where _output/images
// does not record them for HEAD or the runtime's image is not the record's,
// and returns their records in the order of the chart's values.
func Images(t *testing.T, root string) []ImageRecord {
	if _, err := Command(root, "git", "diff", "--quiet", "HEAD"); err != nil {
		t.Fatal("the images build from HEAD; commit or stash the changes first")
	}
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	node := cmp.Or(os.Getenv("KIND_NODE_IMAGE_RECORD"), filepath.Join(root, "_output", "kind-node", "node-image.json"))
	if _, err := os.Stat(node); err != nil {
		if _, err := Command(root, "hack/kind/build-node-image.sh", filepath.Dir(node)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("KIND_NODE_IMAGE_RECORD", node)
	head, err := Command(root, "git", "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"dra-voip-node", "voip-controller", "voip-relay", "rtpengine"}
	var missing []string
	for _, name := range names {
		var rec ImageRecord
		b, _ := os.ReadFile(filepath.Join(root, "_output", "images", name+".json"))
		_ = json.Unmarshal(b, &rec)
		// A Go image is of HEAD; RTPengine's is pinned.
		image := g0a.RTPengineImage
		if name != "rtpengine" {
			image = rec.Image
		}
		id, _ := Command(root, rt.Name, "image", "inspect", "--format", "{{.Id}}", image)
		// docker prints sha256: before an ID; a record may lack it.
		got := strings.TrimPrefix(strings.TrimSpace(string(id)), "sha256:")
		built := got != "" && got == strings.TrimPrefix(rec.ImageID, "sha256:")
		if name != "rtpengine" && rec.Upstream.Commit != strings.TrimSpace(string(head)) {
			built = false
		}
		if !built {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		if _, err := Command(root, "hack/build-images.sh", missing...); err != nil {
			t.Fatal(err)
		}
	}
	var out []ImageRecord
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join(root, "_output", "images", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var rec ImageRecord
		if err := json.Unmarshal(b, &rec); err != nil {
			t.Fatal(err)
		}
		out = append(out, rec)
	}
	return out
}

// checkImage fails when the runtime's image under rec's name is not rec's,
// as after another run built it again, or either ID is empty.
func checkImage(root, runtime string, rec ImageRecord) error {
	id, err := Command(root, runtime, "image", "inspect", "--format", "{{.Id}}", rec.Image)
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

// LoadImages checks the images of recs with checkImage, loads them into
// cluster name with cluster.sh load and returns their digests.
func LoadImages(ctx context.Context, root, runtime, name string, recs []ImageRecord) ([]string, error) {
	args := []string{"load", name}
	for _, rec := range recs {
		if err := checkImage(root, runtime, rec); err != nil {
			return nil, err
		}
		args = append(args, rec.Image)
	}
	out, err := CommandContext(ctx, root, "hack/kind/cluster.sh", args...)
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(out)), nil
}

// NewCluster creates the cluster in dir, loads the images of recs,
// installs the nft rules and the chart with the workers' blocks drawn
// from seed and each of values set, and deletes the cluster when t ends.
func NewCluster(t *testing.T, root, dir string, recs []ImageRecord, seed uint64, values ...string) *Cluster {
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	c, err := makeCluster(t.Context(), root, rt.Name, ClusterName, dir, recs)
	if c != nil {
		t.Cleanup(func() {
			if err := c.delete(context.WithoutCancel(t.Context())); err != nil {
				t.Error(err)
			}
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	c.install(t, seed, values...)
	return c
}

// makeCluster creates cluster name in dir and loads the images of recs. It
// returns the cluster also when the load fails, so that it can be deleted.
func makeCluster(ctx context.Context, root, runtime, name, dir string, recs []ImageRecord) (*Cluster, error) {
	if _, err := CommandContext(ctx, root, "hack/kind/cluster.sh", "create", name, dir); err != nil {
		return nil, err
	}
	c := &Cluster{Root: root, Dir: dir, Name: name, Runtime: runtime, Workers: []string{name + "-worker", name + "-worker2"}, Records: recs}
	var err error
	c.Images, err = LoadImages(ctx, root, runtime, name, recs)
	return c, err
}

// delete deletes the cluster with cluster.sh delete.
func (c *Cluster) delete(ctx context.Context) error {
	_, err := CommandContext(ctx, c.Root, "hack/kind/cluster.sh", "delete", c.Name, c.Dir)
	return err
}

// install installs the nft rules and the chart on the cluster, with the
// workers' blocks drawn from seed and each of values set.
func (c *Cluster) install(t *testing.T, seed uint64, values ...string) {
	var ips, uuids []string
	for _, w := range c.Workers {
		ip, err := Command(c.Root, c.Runtime, "inspect", "--format", fmt.Sprintf("{{(index .NetworkSettings.Networks %q).IPAddress}}", c.Name), w)
		if err != nil {
			t.Fatal(err)
		}
		uuid, err := c.Kubectl("get", "node", w, "-o", "jsonpath={.status.nodeInfo.systemUUID}")
		if err != nil {
			t.Fatal(err)
		}
		ips, uuids = append(ips, strings.TrimSpace(string(ip))), append(uuids, string(uuid))
	}
	eo, err := Command(c.Root, "go", "run", "./hack/demo/manifests", "-seed", fmt.Sprint(seed), "-node", strings.Join(c.Workers, ","),
		"-ip", strings.Join(ips, ","), "-machine-uuid", strings.Join(uuids, ","))
	if err != nil {
		t.Fatal(err)
	}
	c.Manifests = filepath.Join(c.Dir, "manifests.yaml")
	if err := os.WriteFile(c.Manifests, eo, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, w := range c.Workers {
		if _, err := Command(c.Root, "hack/kind/nft.sh", w, c.Manifests); err != nil {
			t.Fatal(err)
		}
	}
	for _, ns := range []string{"voip-ns1", "voip-ns2"} {
		if _, err := c.Kubectl("create", "namespace", ns); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"install", "dra-voip", "deployments/helm/dra-voip", "--create-namespace", "--wait", "--timeout", "5m",
		"--set", "witness.source=none", "--set", "managedNamespaces={voip-ns1,voip-ns2}",
		"--set", "images.node=" + c.Images[0], "--set", "images.controller=" + c.Images[1],
		"--set", "relay.image=" + c.Images[2], "--set", "relay.rtpengineImage=" + c.Images[3], "--set", "relay.protocol=1",
		"--set", fmt.Sprint("node.metricsPort=", NodeMetricsPort), "--set", fmt.Sprint("controller.metricsPort=", ControllerMetricsPort)}
	for _, v := range values {
		args = append(args, "--set", v)
	}
	if _, err := c.Helm(args...); err != nil {
		t.Fatal(err)
	}
}

// Metrics scrapes the metrics of each dra-voip-node and voip-controller
// Pod by app name and node, as dra-voip-node-NODE. It reads dra-voip-node
// through the API server's Pod proxy, and voip-controller from the Pod's
// own node, which the chart's NetworkPolicy always admits. It leaves out a
// Pod that is being deleted.
func (c *Cluster) Metrics() (map[string][]byte, error) {
	var pods struct {
		Items []struct {
			Metadata struct {
				Name    string            `json:"name"`
				Labels  map[string]string `json:"labels"`
				Deleted string            `json:"deletionTimestamp"`
			} `json:"metadata"`
			Spec struct {
				NodeName string `json:"nodeName"`
			} `json:"spec"`
			Status struct {
				PodIP string `json:"podIP"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := c.Get(&pods, "pods", "-n", "dra-voip-system", "-l", "app.kubernetes.io/name in (dra-voip-node,voip-controller)"); err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	var errs []error
	for _, p := range pods.Items {
		if p.Metadata.Deleted != "" {
			continue
		}
		app := p.Metadata.Labels["app.kubernetes.io/name"]
		var b []byte
		var err error
		if app == "voip-controller" {
			b, err = c.Exec(p.Spec.NodeName, "curl", "-fsS", "--max-time", "20",
				"http://"+net.JoinHostPort(p.Status.PodIP, fmt.Sprint(ControllerMetricsPort))+"/metrics")
		} else {
			b, err = c.Kubectl("get", "--raw", fmt.Sprintf("/api/v1/namespaces/dra-voip-system/pods/%s:%d/proxy/metrics", p.Metadata.Name, NodeMetricsPort))
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("metrics of %s: %w", p.Metadata.Name, err))
			continue
		}
		out[app+"-"+p.Spec.NodeName] = b
	}
	return out, errors.Join(errs...)
}

// Snapshot is the objects of every case at one step, for the evidence.
func (c *Cluster) Snapshot() ([]byte, error) {
	return c.Kubectl("get", "-A", "-o", "json",
		"pods,resourceclaims,events,resourceslices,endpointownerships,relayepochs,blockquarantines,relays.dra.voip,nodes,configmaps")
}

// Watch is kubectl get --watch of some objects, written to file.
type Watch struct {
	cmd  *exec.Cmd
	File string
	from time.Time
	done chan struct{}
}

// Watch starts a watch of the objects that args select and waits until
// it lists one, so that it covers what comes after.
func (c *Cluster) Watch(file string, args ...string) (*Watch, error) {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return nil, err
	}
	f, err := os.Create(file)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command("kubectl", append([]string{"--kubeconfig", filepath.Join(c.Dir, "kubeconfig"), "get", "--watch",
		"--output-watch-events", "-o", "json"}, args...)...)
	cmd.Stdout = f
	if err := cmd.Start(); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	w := &Watch{cmd: cmd, File: file, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		_ = f.Close()
		close(w.done)
	}()
	if _, ok := WaitFor(30*time.Second, func() bool { st, err := os.Stat(file); return err == nil && st.Size() > 0 }); !ok {
		_ = cmd.Process.Kill()
		<-w.done
		return nil, fmt.Errorf("kubectl get --watch %s listed nothing in 30 s", strings.Join(args, " "))
	}
	w.from = time.Now()
	return w, nil
}

// Stop ends the watch and reports whether it ran until then. It writes
// that, when the watch had listed its first object and the time of Stop to
// NAME.watch.json beside the watch's NAME.json.
func (w *Watch) Stop() bool {
	at := time.Now()
	whole := true
	select {
	case <-w.done:
		whole = false
	default:
		_ = w.cmd.Process.Kill()
		<-w.done
	}
	b, err := json.Marshal(map[string]any{"from": w.from.UTC(), "stopped": at.UTC(), "whole": whole})
	if err != nil {
		return false
	}
	return os.WriteFile(strings.TrimSuffix(w.File, ".json")+".watch.json", b, 0o644) == nil && whole
}

// BuildImage builds dir's Containerfile, whose base is from, as image and
// loads it into cluster name with LoadImages. It fails when from's tag no
// longer names from's image before the build, or image's tag names another
// image than the build's before the load.
func BuildImage(ctx context.Context, root, runtime, name, dir, image string, from ImageRecord) (string, error) {
	if err := checkImage(root, runtime, from); err != nil {
		return "", err
	}
	iid := filepath.Join(dir, "iid")
	if _, err := Command(root, runtime, "build", "-f", filepath.Join(dir, "Containerfile"), "--iidfile", iid, "-t", image, dir); err != nil {
		return "", err
	}
	id, err := os.ReadFile(iid)
	if err != nil {
		return "", err
	}
	d, err := LoadImages(ctx, root, runtime, name, []ImageRecord{{Image: image, ImageID: strings.TrimSpace(string(id))}})
	if err != nil {
		return "", err
	}
	return d[0], nil
}
