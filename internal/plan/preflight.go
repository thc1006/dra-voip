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
	"fmt"
	"io"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/thc1006/dra-voip/internal/nftcount"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// StateDir is dra-voip-node's state directory on a node.
const StateDir = "/var/lib/dra-voip"

// Result is the outcome of one check item for one subject, a node or an
// object. A warning does not fail the run.
type Result struct {
	Item, Subject string
	Err           error
	Warning       bool
}

// Report is the results of a check run, in order.
type Report []Result

func (r *Report) add(item, subject string, err error) {
	*r = append(*r, Result{Item: item, Subject: subject, Err: err})
}

func (r *Report) warn(item, subject string, err error) {
	*r = append(*r, Result{Item: item, Subject: subject, Err: err, Warning: true})
}

// OK reports whether no item failed.
func (r Report) OK() bool {
	return !slices.ContainsFunc(r, func(x Result) bool { return x.Err != nil && !x.Warning })
}

// Write prints a line per result: ok, warn or FAIL, the item, the subject
// and what is wrong.
func (r Report) Write(w io.Writer) error {
	var b strings.Builder
	for _, x := range r {
		if x.Err != nil {
			x.Err = errors.New(strings.ReplaceAll(x.Err.Error(), "\n", "; "))
		}
		switch {
		case x.Err == nil:
			fmt.Fprintf(&b, "ok   %s %s\n", x.Item, x.Subject)
		case x.Warning:
			fmt.Fprintf(&b, "warn %s %s: %v\n", x.Item, x.Subject, x.Err)
		default:
			fmt.Fprintf(&b, "FAIL %s %s: %v\n", x.Item, x.Subject, x.Err)
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// Exec runs argv as root on node, over ssh or podman exec, with stdin, and
// returns its standard output.
type Exec func(ctx context.Context, node string, stdin io.Reader, argv ...string) ([]byte, error)

// HostFacts is what "dra-voip-plan node-facts" reads on a node.
type HostFacts struct {
	NetNSMode string
	// The sysctls of the host's port ranges, as read.
	PortRange, ReservedPorts, UnprivilegedPortStart string
	Addresses                                       []netip.Addr
	// UDP and TCP are the sockets on the ports node-facts was asked for and,
	// in TCP, on dra-voip-node's readyz port.
	UDP, TCP sockdiag.Dump
	// Owners maps a socket's inode to a process holding it.
	Owners map[uint64]Process
	// OurSpecs are CDI specs of our kind in Containerd's directories other
	// than /var/run/cdi.
	Containerd       ContainerdConfig
	OurSpecs         []string
	KubeletVerbosity string
	// PodSecurity is the level that the host's kube-apiserver enforces in a
	// namespace without a label for it.
	PodSecurity string
	// Errs says why a probe failed, by item; state-dir, peer-pidfd,
	// vmgenid and nft have no other result.
	Errs map[string]string
}

// Process is a process by its command and its parent's.
type Process struct{ Comm, Parent string }

// probeScript runs the program it reads from stdin with its arguments.
const probeScript = `f=$(mktemp) && trap 'rm -f "$f"' EXIT && cat >"$f" && chmod 0700 "$f" && "$f" "$@"`

// readHost runs probe, a dra-voip-plan binary for the node, as node-facts
// on node with the nft counters and the ports of the node's blocks.
func readHost(ctx context.Context, ex Exec, node string, probe []byte, blocks []namedBlock, installed bool) (HostFacts, error) {
	var f HostFacts
	argv := []string{"sh", "-c", probeScript, "sh", "node-facts"}
	if installed {
		argv = append(argv, "-installed")
	}
	if len(blocks) > 0 {
		var cs, ps []string
		for _, b := range blocks {
			cs = append(cs, nftcount.MediaCounter(b.name))
			for _, p := range blockPorts(b.block) {
				ps = append(ps, p.String())
			}
		}
		argv = append(argv, "-counters", strings.Join(cs, ","), "-ports", strings.Join(ps, ","))
	}
	out, err := ex(ctx, node, bytes.NewReader(probe), argv...)
	if err != nil {
		return f, err
	}
	d := json.NewDecoder(bytes.NewReader(out))
	d.DisallowUnknownFields()
	if err := d.Decode(&f); err != nil {
		return f, fmt.Errorf("node-facts: %w", err)
	}
	return f, nil
}

// checkHost adds the results of the node's host probes; the state
// directory's only before the install.
func checkHost(r *Report, node string, f HostFacts, installed bool) {
	if !installed {
		r.add("state-dir", node, errOf(f.Errs["state-dir"]))
	}
	r.add("peer-pidfd", node, errOf(f.Errs["peer-pidfd"]))
	if f.NetNSMode == "ioctl" {
		r.add("netns-ioctl", node, nil)
	} else {
		r.warn("netns-ioctl", node, fmt.Errorf("mode %q: callers' network namespaces are read from /proc", f.NetNSMode))
	}
	if e := f.Errs["vmgenid"]; e != "" {
		r.warn("vmgenid", node, errors.New(e))
	} else {
		r.add("vmgenid", node, nil)
	}
}

func errOf(s string) error {
	if s == "" {
		return nil
	}
	return errors.New(s)
}

// notChecked are the preflight items of the G1 design not written yet;
// until they are, preflight fails.
const notChecked = "device classes, G0b relay Pods, rendered ledgers, " +
	"cdiSpecDirs, nft rules"

// Preflight runs the checks of a cluster before dra-voip is installed or
// upgraded. probe is the dra-voip-plan binary that ex runs on each node.
// Without an inv, a warning says that no node is compared with it.
func Preflight(ctx context.Context, kc kubernetes.Interface, rs Records, ex Exec, probe []byte, inv *Inventory) (Report, error) {
	r, err := checkNodes(ctx, kc, rs, ex, probe, inv, false)
	if err != nil {
		return nil, err
	}
	r.add("not-checked", "cluster", errors.New(notChecked))
	return r, nil
}

var errNoNode = errors.New("the inventory names it, but the cluster has no such Node")

// noBlocks turns the passes in r of the items that check a node's blocks
// into warnings: no block of the node is known.
func noBlocks(r Report) {
	for i, x := range r {
		if x.Err == nil && slices.Contains([]string{"host-ports", "block-sockets", "nft"}, x.Item) {
			r[i].Err, r[i].Warning = errors.New("no block checked: no record has one for the node, and no inventory names the node"), true
		}
	}
}

// checkNodes runs the node items, before the install or after it. The blocks
// are those recorded and, in inv, those to be recorded.
func checkNodes(ctx context.Context, kc kubernetes.Interface, rs Records, ex Exec, probe []byte, inv *Inventory, installed bool) (Report, error) {
	nodes, err := kc.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var l layout
	var lerr error
	if inv != nil {
		l, lerr = inv.layout()
	}
	blocks, err := nodeBlocks(ctx, rs, l.blocks)
	if err != nil {
		return nil, err
	}
	var r Report
	nodePort, err := nodePortRange(ctx, kc)
	r.add("node-port-range", "cluster", err)
	for _, n := range nodes.Items {
		first := len(r)
		f, err := readHost(ctx, ex, n.Name, probe, blocks[n.Name], installed)
		if err != nil {
			r.add("node-facts", n.Name, err)
			continue
		}
		checkHost(&r, n.Name, f, installed)
		checkPorts(&r, n.Name, f, nodePort, blocks[n.Name], installed)
		if want, ok := l.nodes[n.Name]; ok {
			r.add("unprivileged-port-start", n.Name, sameStart(f, want))
		}
		_, cp := n.Labels["node-role.kubernetes.io/control-plane"]
		checkRuntime(&r, n.Name, f, !cp)
		if cp {
			r.add("pod-security", n.Name, podSecurity(f))
		}
		if _, ok := l.nodes[n.Name]; !ok && len(blocks[n.Name]) == 0 {
			noBlocks(r[first:])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(l.nodes)) {
		if !slices.ContainsFunc(nodes.Items, func(n corev1.Node) bool { return n.Name == name }) {
			r.add("unprivileged-port-start", name, errNoNode)
		}
	}
	switch {
	case inv == nil:
		r.warn("unprivileged-port-start", "inventory", errors.New("not checked: no inventory given"))
	case lerr != nil:
		r.add("unprivileged-port-start", "inventory", lerr)
	}
	return r, nil
}

// podSecurity fails unless f's kube-apiserver enforces baseline or restricted
// by default, which the chart cannot set.
func podSecurity(f HostFacts) error {
	if e := f.Errs["pod-security"]; e != "" {
		return errors.New(e)
	}
	if f.PodSecurity == "baseline" || f.PodSecurity == "restricted" {
		return nil
	}
	return fmt.Errorf("kube-apiserver enforces the Pod Security level %q by default, not baseline", f.PodSecurity)
}

// sameStart fails unless the node's ip_unprivileged_port_start is want's.
func sameStart(f HostFacts, want endpoint.NodeFacts) error {
	if f.UnprivilegedPortStart == strconv.Itoa(int(want.UnprivilegedPortStart)) {
		return nil
	}
	return fmt.Errorf("ip_unprivileged_port_start is %s, and %d in the inventory", f.UnprivilegedPortStart, want.UnprivilegedPortStart)
}

// MetricsAddress checks that inv lists, under the metrics of each of its
// nodes, the listener that dra-voip-node binds with the chart value
// node.metricsPort port: TCP on the Node's first InternalIP, which the chart
// passes as the Pod's status.hostIP. A node of inv without a Node fails;
// port 0 binds no listener, and one warning says that nothing is checked. A
// Node inv does not name has no blocks and is not checked.
func MetricsAddress(ctx context.Context, kc kubernetes.Interface, inv *Inventory, port uint16) (Report, error) {
	var r Report
	if port == 0 {
		r.warn("metrics-address", "inventory", errors.New("not checked: no node.metricsPort given"))
		return r, nil
	}
	l, err := inv.layout()
	if err != nil {
		r.add("metrics-address", "inventory", err)
		return r, nil
	}
	nodes, err := kc.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(l.nodes)) {
		i := slices.IndexFunc(nodes.Items, func(n corev1.Node) bool { return n.Name == name })
		if i < 0 {
			r.add("metrics-address", name, errNoNode)
			continue
		}
		r.add("metrics-address", name, metricsListed(nodes.Items[i], l.nodes[name].Metrics, port))
	}
	return r, nil
}

// metricsListed fails unless listed has TCP on n's first InternalIP and port.
func metricsListed(n corev1.Node, listed []endpoint.HostListener, port uint16) error {
	i := slices.IndexFunc(n.Status.Addresses, func(a corev1.NodeAddress) bool { return a.Type == corev1.NodeInternalIP })
	if i < 0 {
		return errors.New("the Node has no InternalIP")
	}
	ip, err := netip.ParseAddr(n.Status.Addresses[i].Address)
	if err != nil {
		return err
	}
	want := netip.AddrPortFrom(ip, port)
	if slices.ContainsFunc(listed, func(h endpoint.HostListener) bool {
		return h.Transport == "TCP" && netip.AddrPortFrom(h.BindIP, h.Port) == want
	}) {
		return nil
	}
	return fmt.Errorf("node.metricsPort binds TCP %s, which the inventory does not list under the node's metrics", want)
}
