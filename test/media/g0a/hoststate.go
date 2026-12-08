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

package g0a

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"

	"github.com/thc1006/dra-voip/test/media/bridgenf"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// HostState is one reading of the netns of the G0a bridge: the host's
// bridge netfilter modules, the netns's bridge-nf-call settings, nil when
// it has none, the bridge's flags and the netns's ruleset. Errors say
// which reads failed.
type HostState struct {
	BrNetfilterLoaded       bool                `json:"brNetfilterLoaded"`
	NfConntrackBridgeLoaded bool                `json:"nfConntrackBridgeLoaded"`
	Global                  *runjson.NFCall     `json:"global"`
	Bridge                  runjson.BridgeFlags `json:"bridge"`
	Ruleset                 runjson.Ruleset     `json:"ruleset"`
	Errors                  []string            `json:"errors,omitempty"`
}

// catOrAbsent prints $1, or "absent" if it does not exist.
const catOrAbsent = `if [ -e "$1" ]; then cat "$1"; else echo absent; fi`

// ReadHostState reads the state of bridge's netns through rt. It only
// reads: G0a records the state its runs had, and one it set would be a
// state no run was measured in.
func ReadHostState(ctx context.Context, rt *containers.Runtime, bridge string) HostState {
	var s HostState
	// podman finds commands in its own PATH, which for a user lacks /usr/sbin.
	nft := []string{"/usr/sbin/nft", "-j", "list", "ruleset"}
	if rt.Name == "docker" {
		nft = append([]string{"sudo", "-n"}, nft...)
	}
	for _, r := range []struct {
		name string
		read func() error
	}{
		{"lsmod", func() error {
			out, _, err := rt.Host(ctx, "lsmod")
			s.BrNetfilterLoaded, s.NfConntrackBridgeLoaded = bridgenf.ParseLsmod(string(out))
			return err
		}},
		{"bridge-nf-call", func() error {
			g, err := bridgenf.ReadGlobal(func(name string) ([]byte, error) {
				out, err := rt.InNetns(ctx, "sh", "-c", catOrAbsent, "sh", "/proc/sys/net/bridge/"+name)
				if err == nil && string(out) == "absent\n" {
					return nil, fs.ErrNotExist
				}
				return out, err
			})
			if g != nil {
				s.Global = &runjson.NFCall{BridgeNfCallIptables: g.IPTables, BridgeNfCallIp6tables: g.IP6Tables, BridgeNfCallArptables: g.ARPTables}
			}
			return err
		}},
		{"ip link show " + bridge, func() error {
			out, err := rt.InNetns(ctx, "ip", "-d", "-j", "link", "show", bridge)
			if err != nil {
				return err
			}
			name, f, err := bridgenf.ParseLink(out)
			s.Bridge = runjson.BridgeFlags{Name: name, NFCallIptables: f.IPTables, NFCallIp6tables: f.IP6Tables, NFCallArptables: f.ARPTables}
			return err
		}},
		{"nft list ruleset", func() error {
			out, err := rt.InNetns(ctx, nft...)
			if err != nil {
				return err
			}
			s.Ruleset.RulesetSHA256 = runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256(out)))
			ct, err := bridgenf.CtRules(out)
			nat, natErr := natChain(out)
			s.Ruleset.CtRules, s.Ruleset.NatChain = ct, nat
			return errors.Join(err, natErr)
		}},
	} {
		if err := r.read(); err != nil {
			s.Errors = append(s.Errors, r.name+": "+err.Error())
		}
	}
	return s
}

// natChain reports whether the output of nft -j list ruleset has a chain
// of type nat.
func natChain(nftJSON []byte) (bool, error) {
	var doc struct {
		Nftables []struct {
			Chain *struct {
				Type string `json:"type"`
			} `json:"chain"`
		} `json:"nftables"`
	}
	if err := json.Unmarshal(nftJSON, &doc); err != nil {
		return false, fmt.Errorf("nft JSON: %w", err)
	}
	for _, o := range doc.Nftables {
		if o.Chain != nil && o.Chain.Type == "nat" {
			return true, nil
		}
	}
	return false, nil
}
