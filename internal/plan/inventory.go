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
	"fmt"
	"io"
	"os"

	"github.com/thc1006/dra-voip/internal/files"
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

// Load reads the inventory file at path: at most 1 MiB of
// UTF-8 JSON, decoded strictly, with the apiVersion and kind of an
// inventory. Plan checks the rest.
func Load(path string) (*Inventory, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxInventory+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxInventory {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxInventory)
	}
	var inv Inventory
	if err := files.DecodeStrict(b, &inv); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if inv.APIVersion == nil || *inv.APIVersion != inventoryAPIVersion || inv.Kind == nil || *inv.Kind != inventoryKind {
		return nil, fmt.Errorf("%s: not an apiVersion %s kind %s", path, inventoryAPIVersion, inventoryKind)
	}
	return &inv, nil
}
