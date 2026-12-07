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

// Package bridgenf reads whether bridged frames can reach the IP layer's
// netfilter hooks or conntrack on a host. Those hooks would add delay to
// media between VMs or containers, and no capture could tell that delay
// apart from the network's.
package bridgenf

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
)

// Flags are the three bridge-nf-call settings, global or of one bridge.
type Flags struct {
	IPTables  int `json:"ipTables"`
	IP6Tables int `json:"ip6Tables"`
	ARPTables int `json:"arpTables"`
}

// ParseLsmod reports whether br_netfilter and nf_conntrack_bridge are
// loaded. Only lsmod's first column counts, not the users of a module.
func ParseLsmod(text string) (brNF, nfctBridge bool) {
	for l := range strings.SplitSeq(text, "\n") {
		f := strings.Fields(l)
		if len(f) == 0 {
			continue
		}
		switch f[0] {
		case "br_netfilter":
			brNF = true
		case "nf_conntrack_bridge":
			nfctBridge = true
		}
	}
	return brNF, nfctBridge
}

var globalNames = [3]string{"bridge-nf-call-iptables", "bridge-nf-call-ip6tables", "bridge-nf-call-arptables"}

// ReadGlobal reads the three global settings through read, which gets a
// file name in /proc/sys/net/bridge and fails with fs.ErrNotExist for a
// missing file. br_netfilter registers all three, so it returns nil
// without an error when none exists; some missing is an error.
func ReadGlobal(read func(name string) ([]byte, error)) (*Flags, error) {
	var v [3]int
	missing := 0
	for i, name := range globalNames {
		b, err := read(name)
		if errors.Is(err, fs.ErrNotExist) {
			missing++
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if v[i], err = strconv.Atoi(strings.TrimSpace(string(b))); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	switch missing {
	case 0:
		return &Flags{IPTables: v[0], IP6Tables: v[1], ARPTables: v[2]}, nil
	case len(globalNames):
		return nil, nil
	}
	return nil, fmt.Errorf("%d of the %d bridge-nf-call settings are missing", missing, len(globalNames))
}

// ParseLink returns the name and flags of the bridge in the output of
// ip -d -j link show <bridge>.
func ParseLink(ipDetailsJSON []byte) (string, Flags, error) {
	var links []struct {
		Name     string `json:"ifname"`
		LinkInfo struct {
			Kind string `json:"info_kind"`
			Data struct {
				IPTables  *int `json:"nf_call_iptables"`
				IP6Tables *int `json:"nf_call_ip6tables"`
				ARPTables *int `json:"nf_call_arptables"`
			} `json:"info_data"`
		} `json:"linkinfo"`
	}
	if err := json.Unmarshal(ipDetailsJSON, &links); err != nil {
		return "", Flags{}, fmt.Errorf("ip link JSON: %w", err)
	}
	if len(links) != 1 {
		return "", Flags{}, fmt.Errorf("ip link JSON has %d links, want 1", len(links))
	}
	l := links[0]
	if l.LinkInfo.Kind != "bridge" {
		return "", Flags{}, fmt.Errorf("%s is a %q link, not a bridge", l.Name, l.LinkInfo.Kind)
	}
	d := l.LinkInfo.Data
	if d.IPTables == nil || d.IP6Tables == nil || d.ARPTables == nil {
		return "", Flags{}, fmt.Errorf("%s: ip link JSON lacks an nf_call flag", l.Name)
	}
	return l.Name, Flags{IPTables: *d.IPTables, IP6Tables: *d.IP6Tables, ARPTables: *d.ARPTables}, nil
}
