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
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/netip"
	"os"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// The apiVersion and kind of an inventory file.
const (
	inventoryAPIVersion = "plan.dra.voip/v1alpha1"
	inventoryKind       = "Inventory"
)

// maxInventory is the size limit of an inventory file.
const maxInventory = 1 << 20

// Inventory is the planner's input: the cluster's NodePort range, the
// nodes by name and every block, in the order of its record's
// spec.blocks. RetiredStatus is status.retiredBlocks, clean by device
// name. A nil pointer is a field that was missing or null.
type Inventory struct {
	APIVersion           *string                   `json:"apiVersion"`
	Kind                 *string                   `json:"kind"`
	ServiceNodePortRange *Range                    `json:"serviceNodePortRange"`
	Nodes                map[string]*InventoryNode `json:"nodes"`
	Blocks               []*InventoryBlock         `json:"blocks"`
	RetiredStatus        map[string]*bool          `json:"retiredStatus"`
}

// Range is the ports First to Last.
type Range struct {
	First *int64 `json:"first"`
	Last  *int64 `json:"last"`
}

// InventoryNode is what the inventory script read on a node.
type InventoryNode struct {
	Addresses               []*string   `json:"addresses"`
	IPLocalPortRange        *Range      `json:"ipLocalPortRange"`
	IPLocalReservedPorts    []*Range    `json:"ipLocalReservedPorts"`
	IPUnprivilegedPortStart *int64      `json:"ipUnprivilegedPortStart"`
	Metrics                 []*Listener `json:"metrics,omitempty"`
}

// Listener is a socket: a block's gate or backend, or a metrics listener.
type Listener struct {
	Transport *string `json:"transport"`
	BindIP    *string `json:"bindIP"`
	Port      *int64  `json:"port"`
}

// InventoryBlock is a block and its record. GivenName, if set, is the
// device name the record already has.
type InventoryBlock struct {
	NodeName      *string   `json:"nodeName"`
	SchemaVersion *string   `json:"schemaVersion"`
	Realm         *string   `json:"realm"`
	LocalIP       *string   `json:"localIP"`
	IPFamily      *string   `json:"ipFamily"`
	AdvertisedIP  *string   `json:"advertisedIP"`
	MediaFirst    *int64    `json:"mediaFirst"`
	MediaLast     *int64    `json:"mediaLast"`
	GateIngress   *Listener `json:"gateIngress"`
	RelayBackend  *Listener `json:"relayBackend"`
	KamailioSetID *int64    `json:"kamailioSetID"`
	Authority     *string   `json:"authority"`
	Retired       *bool     `json:"retired"`
	GivenName     *string   `json:"givenName,omitempty"`
}

// Load reads the inventory file at path: at most 1 MiB of UTF-8 JSON,
// decoded strictly, with the apiVersion and kind of an inventory. Plan
// checks the rest.
func Load(path string) (*Inventory, error) {
	b, err := readFile(path)
	if err != nil {
		return nil, err
	}
	inv, err := decode(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return inv, nil
}

// readFile reads path, which must not be larger than maxInventory.
func readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxInventory+1))
	if err == nil && len(b) > maxInventory {
		err = fmt.Errorf("%s is larger than %d bytes", path, maxInventory)
	}
	return b, err
}

func decode(b []byte) (*Inventory, error) {
	var inv Inventory
	if err := files.DecodeStrict(b, &inv); err != nil {
		return nil, err
	}
	if inv.APIVersion == nil || *inv.APIVersion != inventoryAPIVersion || inv.Kind == nil || *inv.Kind != inventoryKind {
		return nil, fmt.Errorf("not an apiVersion %s kind %s", inventoryAPIVersion, inventoryKind)
	}
	return &inv, nil
}

// layout is an inventory as the endpoint checks take it: the facts of each
// node, the host listeners of all nodes and the blocks in inventory order,
// named by their device names.
type layout struct {
	nodes  map[string]endpoint.NodeFacts
	host   []endpoint.HostListener
	blocks []endpoint.Placed
}

// problems are what is wrong with an inventory, one line each.
type problems []error

func (p *problems) add(format string, a ...any) { *p = append(*p, fmt.Errorf(format, a...)) }

// need returns *v, or adds that field is missing.
func need[T any](p *problems, field string, v *T) T {
	if v == nil {
		p.add("%s: missing", field)
		var zero T
		return zero
	}
	return *v
}

func (p *problems) port(field string, v *int64) uint16 {
	n := need(p, field, v)
	if v != nil && (n < 0 || n > math.MaxUint16) {
		p.add("%s: %d is outside 0 to 65535", field, n)
	}
	return uint16(n)
}

func (p *problems) portRange(field string, r *Range) endpoint.PortRange {
	if r == nil {
		p.add("%s: missing", field)
		return endpoint.PortRange{}
	}
	pr := endpoint.PortRange{First: p.port(field+".first", r.First), Last: p.port(field+".last", r.Last)}
	if pr.First > pr.Last {
		p.add("%s: first %d is above last %d", field, pr.First, pr.Last)
	}
	return pr
}

func (p *problems) listener(field string, l *Listener) endpoint.RawListener {
	if l == nil {
		p.add("%s: missing", field)
		return endpoint.RawListener{}
	}
	return endpoint.RawListener{Transport: need(p, field+".transport", l.Transport),
		BindIP: need(p, field+".bindIP", l.BindIP), Port: need(p, field+".port", l.Port)}
}

// node returns the facts of node name and its metrics listeners.
func (p *problems) node(name string, n *InventoryNode, nodePort endpoint.PortRange) endpoint.NodeFacts {
	field := "nodes." + name
	if n == nil {
		p.add("%s: missing", field)
		return endpoint.NodeFacts{}
	}
	f := endpoint.NodeFacts{NodePort: &nodePort, Ephemeral: p.portRange(field+".ipLocalPortRange", n.IPLocalPortRange),
		UnprivilegedPortStart: p.port(field+".ipUnprivilegedPortStart", n.IPUnprivilegedPortStart)}
	if n.Addresses == nil || n.IPLocalReservedPorts == nil {
		p.add("%s: addresses and ipLocalReservedPorts are required", field)
	}
	for i, a := range n.Addresses {
		ip, err := netip.ParseAddr(need(p, fmt.Sprintf("%s.addresses[%d]", field, i), a))
		if a != nil && err != nil {
			p.add("%s.addresses[%d]: %v", field, i, err)
		}
		f.Addresses = append(f.Addresses, ip)
	}
	for i, r := range n.IPLocalReservedPorts {
		f.Reserved = append(f.Reserved, p.portRange(fmt.Sprintf("%s.ipLocalReservedPorts[%d]", field, i), r))
	}
	for i, m := range n.Metrics {
		mf := fmt.Sprintf("%s.metrics[%d]", field, i)
		if m == nil {
			p.add("%s: missing", mf)
			continue
		}
		ip, err := netip.ParseAddr(need(p, mf+".bindIP", m.BindIP))
		if m.BindIP != nil && err != nil {
			p.add("%s.bindIP: %v", mf, err)
		}
		f.Metrics = append(f.Metrics, endpoint.HostListener{Node: name, Name: "metrics",
			Transport: need(p, mf+".transport", m.Transport), BindIP: ip, Port: p.port(mf+".port", m.Port)})
	}
	return f
}

// layout checks the inventory's fields; Plan checks the collisions.
func (inv *Inventory) layout() (layout, error) {
	var p problems
	l := layout{nodes: map[string]endpoint.NodeFacts{}}
	nodePort := p.portRange("serviceNodePortRange", inv.ServiceNodePortRange)
	if inv.Nodes == nil || inv.Blocks == nil || inv.RetiredStatus == nil {
		p.add("nodes, blocks and retiredStatus are required")
	}
	for _, name := range slices.Sorted(maps.Keys(inv.Nodes)) {
		f := p.node(name, inv.Nodes[name], nodePort)
		l.nodes[name] = f
		l.host = append(append(l.host, endpoint.NodeHostListeners(name)...), f.Metrics...)
	}
	first := map[string]int{}        // a record's first block
	records := map[string][]string{} // by node
	for i, b := range inv.Blocks {
		pb, ok := p.block(fmt.Sprintf("blocks[%d]", i), b, inv.Nodes)
		if !ok {
			continue
		}
		if slices.ContainsFunc(l.blocks, func(o endpoint.Placed) bool { return o.Name == pb.Name }) {
			p.add("blocks[%d]: the same block as an earlier one, %s", i, pb.Name)
			continue
		}
		key := pb.Block.Realm + "." + pb.Block.LocalIP.String()
		if j, seen := first[key]; !seen {
			first[key] = i
			records[pb.Node] = append(records[pb.Node], key)
		} else if *inv.Blocks[j].NodeName != pb.Node || *inv.Blocks[j].IPFamily != *b.IPFamily {
			p.add("blocks[%d]: nodeName or ipFamily differs from blocks[%d], of the same record %s", i, j, key)
		}
		l.blocks = append(l.blocks, pb)
	}
	for _, node := range slices.Sorted(maps.Keys(records)) {
		if err := endpoint.OneRecord(node, len(records[node])); err != nil {
			p.add("%v: %s", err, strings.Join(records[node], ", "))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(inv.RetiredStatus)) {
		i := slices.IndexFunc(l.blocks, func(b endpoint.Placed) bool { return b.Name == name })
		if i < 0 || !l.blocks[i].Retired {
			p.add("retiredStatus.%s: no retired block has that name", name)
			continue
		}
		clean := need(&p, "retiredStatus."+name, inv.RetiredStatus[name])
		l.blocks[i].Clean = &clean
	}
	return l, errors.Join(p...)
}

// block parses block b of the inventory, unless a field is wrong.
func (p *problems) block(field string, b *InventoryBlock, nodes map[string]*InventoryNode) (endpoint.Placed, bool) {
	if b == nil {
		p.add("%s: missing", field)
		return endpoint.Placed{}, false
	}
	n := len(*p)
	node := need(p, field+".nodeName", b.NodeName)
	if _, ok := nodes[node]; b.NodeName != nil && !ok {
		p.add("%s.nodeName: %q is not in nodes", field, node)
	}
	if v := need(p, field+".schemaVersion", b.SchemaVersion); b.SchemaVersion != nil && v != endpoint.SchemaLine {
		p.add("%s.schemaVersion: %q, want %s", field, v, endpoint.SchemaLine)
	}
	if v := need(p, field+".ipFamily", b.IPFamily); b.IPFamily != nil && v != "IPv4" {
		p.add("%s.ipFamily: %q, want IPv4", field, v)
	}
	raw := endpoint.RawBlock{Realm: need(p, field+".realm", b.Realm), LocalIP: need(p, field+".localIP", b.LocalIP),
		AdvertisedIP: need(p, field+".advertisedIP", b.AdvertisedIP),
		MediaFirst:   need(p, field+".mediaFirst", b.MediaFirst), MediaLast: need(p, field+".mediaLast", b.MediaLast),
		GateIngress: p.listener(field+".gateIngress", b.GateIngress), RelayBackend: p.listener(field+".relayBackend", b.RelayBackend),
		KamailioSetID: need(p, field+".kamailioSetID", b.KamailioSetID), Authority: need(p, field+".authority", b.Authority)}
	retired := need(p, field+".retired", b.Retired)
	if len(*p) > n {
		return endpoint.Placed{}, false
	}
	blk, err := endpoint.ParseBlock(raw)
	if err == nil && b.GivenName != nil {
		err = endpoint.CheckName(*b.GivenName, blk)
	}
	if err != nil {
		p.add("%s: %v", field, err)
		return endpoint.Placed{}, false
	}
	return endpoint.Placed{Node: node, Name: endpoint.DeviceName(blk), Block: blk, Retired: retired}, true
}
