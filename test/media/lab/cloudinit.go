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

package lab

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/netip"
)

// SeedInput is what the cloud-init seed of one VM holds besides its files.
// HostKeyPrivate and HostKeyPublic are the VM's ed25519 SSH host key, made
// for each build so that known_hosts can pin it before the first boot.
type SeedInput struct {
	VM                                                          VM
	BuildID, User, AuthorizedKey, HostKeyPrivate, HostKeyPublic string
	Versions                                                    Versions
}

// writeJSON encodes v after prefix as JSON, which YAML readers take too,
// indented by two spaces and without HTML escapes.
func writeJSON(prefix string, v any) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(prefix)
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// MetaData returns the NoCloud meta-data of in.VM. The instance ID names the
// build, so a rebuilt VM runs cloud-init's first boot again.
func MetaData(in SeedInput) ([]byte, error) {
	if _, err := VMUUID(in.VM.Name); err != nil {
		return nil, err
	}
	if err := CheckBuildID(in.BuildID); err != nil {
		return nil, err
	}
	return writeJSON("", map[string]string{
		"instance-id":    DomainName(in.VM.Name) + "-" + in.BuildID,
		"local-hostname": in.VM.Name,
	})
}

type ethernet struct {
	Match       map[string]string   `json:"match"`
	SetName     string              `json:"set-name"`
	Addresses   []string            `json:"addresses"`
	LinkLocal   []string            `json:"link-local"`
	AcceptRA    bool                `json:"accept-ra"`
	Routes      []map[string]string `json:"routes,omitempty"`
	Nameservers *struct {
		Addresses []string `json:"addresses"`
	} `json:"nameservers,omitempty"`
}

// NetworkConfig returns the version 2 network config of v: static addresses
// on both NICs, found by MAC and renamed mgmt0 and media0, the default route
// and DNS through the lab-mgmt gateway, and on UA VMs a blackhole route for
// 192.0.2.0/24 on lab-media. The VMs are IPv4 only: no link-local address
// and no router advertisements on either NIC, so they send no IPv6 at all
// on the lab networks.
func (l Lab) NetworkConfig(v VM) ([]byte, error) {
	if MgmtMAC(v) == "" || MediaMAC(v) == "" {
		return nil, fmt.Errorf("lab VM %s needs an IPv4 lab-mgmt address and a primary lab-media address", v.Name)
	}
	gw := l.MgmtGateway.String()
	mgmt := ethernet{
		Match:     map[string]string{"macaddress": MgmtMAC(v)},
		SetName:   "mgmt0",
		Addresses: []string{netip.PrefixFrom(v.Mgmt, l.MgmtPrefix.Bits()).String()},
		LinkLocal: []string{},
		Routes:    []map[string]string{{"to": "default", "via": gw}},
	}
	mgmt.Nameservers = &struct {
		Addresses []string `json:"addresses"`
	}{[]string{gw}}
	media := ethernet{Match: map[string]string{"macaddress": MediaMAC(v)}, SetName: "media0", LinkLocal: []string{}}
	for _, a := range v.Media {
		media.Addresses = append(media.Addresses, netip.PrefixFrom(a, l.MediaPrefix.Bits()).String())
	}
	if v.Role == RoleUA {
		media.Routes = []map[string]string{{"to": "192.0.2.0/24", "type": "blackhole"}}
	}
	return writeJSON("", map[string]any{
		"version":   2,
		"ethernets": map[string]ethernet{"mgmt0": mgmt, "media0": media},
	})
}
