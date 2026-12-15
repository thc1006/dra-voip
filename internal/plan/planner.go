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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// Output is what the planner writes: every record of the inventory, in
// the order of its first block.
type Output struct {
	APIVersion string         `json:"apiVersion"`
	Kind       string         `json:"kind"`
	Records    []OutputRecord `json:"records"`
}

// OutputRecord is the spec of one EndpointOwnership, without owners, and
// the node of its blocks.
type OutputRecord struct {
	Name     string                `json:"name"`
	NodeName string                `json:"nodeName"`
	Realm    string                `json:"realm"`
	LocalIP  string                `json:"localIP"`
	IPFamily string                `json:"ipFamily"`
	Blocks   []v1alpha1.BlockEntry `json:"blocks"`
}

// Plan checks inv and returns its records. Its error has a line for each
// wrong field or, if there are none, for each collision.
func Plan(inv *Inventory) (*Output, error) {
	l, err := inv.layout()
	if err != nil {
		return nil, err
	}
	var cs []endpoint.Collision
	for _, name := range slices.Sorted(maps.Keys(l.nodes)) {
		cs = append(cs, endpoint.NodeCollisions(name, l.nodes[name])...)
	}
	out := &Output{APIVersion: inventoryAPIVersion, Kind: "Plan"}
	for i, b := range l.blocks {
		out.add(b)
		if b.Retired {
			continue
		}
		// Each pair of live blocks once, and each live block against
		// every retired one.
		var existing []endpoint.Placed
		for j, e := range l.blocks {
			if j < i || j > i && e.Retired {
				existing = append(existing, e)
			}
		}
		cs = append(cs, endpoint.Collisions(existing, l.host, b)...)
		cs = append(cs, endpoint.HostCollisions(b.Name, b.Block, l.nodes[b.Node])...)
	}
	var errs []error
	for _, c := range cs {
		errs = append(errs, errors.New(c.String()))
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return out, nil
}

// add appends b to its record.
func (o *Output) add(b endpoint.Placed) {
	k := b.Block
	name := k.Realm + "." + k.LocalIP.String()
	i := slices.IndexFunc(o.Records, func(r OutputRecord) bool { return r.Name == name })
	if i < 0 {
		i = len(o.Records)
		o.Records = append(o.Records, OutputRecord{Name: name, NodeName: b.Node, Realm: k.Realm, LocalIP: k.LocalIP.String(), IPFamily: "IPv4"})
	}
	l := func(l endpoint.Listener) v1alpha1.ListenerSpec {
		return v1alpha1.ListenerSpec{Transport: l.Transport, BindIP: l.BindIP.String(), Port: int32(l.Port)}
	}
	o.Records[i].Blocks = append(o.Records[i].Blocks, v1alpha1.BlockEntry{Name: b.Name, AdvertisedIP: k.AdvertisedIP.String(),
		MediaFirst: int64(k.MediaFirst), MediaLast: int64(k.MediaLast), GateIngress: l(k.GateIngress), RelayBackend: l(k.RelayBackend),
		KamailioSetID: k.KamailioSetID, Authority: string(k.Authority), Retired: b.Retired})
}

// LoadOutput reads a file WriteOutput wrote, as strictly as Load, and
// returns it with the SHA-256 of its bytes.
func LoadOutput(path string) (*Output, [sha256.Size]byte, error) {
	b, err := readFile(path)
	if err != nil {
		return nil, [sha256.Size]byte{}, err
	}
	var o Output
	if err := files.DecodeStrict(b, &o); err != nil {
		return nil, [sha256.Size]byte{}, fmt.Errorf("%s: %w", path, err)
	}
	if o.APIVersion != inventoryAPIVersion || o.Kind != "Plan" {
		return nil, [sha256.Size]byte{}, fmt.Errorf("%s: not an apiVersion %s kind Plan", path, inventoryAPIVersion)
	}
	return &o, sha256.Sum256(b), nil
}

// WriteOutput writes o as JSON to a new file at path. It replaces no file
// and follows no symlink there, so it cannot overwrite the inventory.
func WriteOutput(path string, o *Output) error {
	b, err := json.MarshalIndent(o, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}
