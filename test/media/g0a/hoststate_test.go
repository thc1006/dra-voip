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
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

const (
	lsmodBrNF   = "Module                  Size  Used by\nbr_netfilter           32768  0\nbridge                417792  1 br_netfilter\n"
	bridgeLinkJ = `[{"ifname":"podman4","linkinfo":{"info_kind":"bridge","info_data":{"nf_call_iptables":0,"nf_call_ip6tables":0,"nf_call_arptables":0}}}]`
	// The rules a rootless network with NAT adds to the netns.
	natRuleset = `{"nftables":[{"chain":{"family":"inet","table":"netavark","name":"nat","type":"nat","hook":"postrouting","prio":100}},` +
		`{"rule":{"family":"inet","table":"netavark","chain":"forward","expr":[{"match":{"op":"in","left":{"ct":{"key":"state"}},"right":["established"]}}]}}]}`
)

// hostStateFake answers the netns reads of ReadHostState, with sysctl as
// each bridge-nf-call setting.
func hostStateFake(t *testing.T, sysctl string) *fake {
	return newFake(t).
		on("unshare --rootless-netns sh -c "+catOrAbsent+" sh /proc/sys/net/bridge/", fixed(sysctl, nil)).
		on("unshare --rootless-netns ip -d -j link show podman4", fixed(bridgeLinkJ, nil)).
		on("unshare --rootless-netns /usr/sbin/nft -j list ruleset", fixed(natRuleset, nil))
}

// lsmodHost answers lsmod on the host and logs the call in log.
func lsmodHost(log *[]string) func(context.Context, ...string) ([]byte, []byte, error) {
	return func(_ context.Context, args ...string) ([]byte, []byte, error) {
		*log = append(*log, strings.Join(args, " "))
		return []byte(lsmodBrNF), nil, nil
	}
}

func TestReadHostState(t *testing.T) {
	var host []string
	f := hostStateFake(t, "1\n")
	rt := f.runtime()
	rt.Host = lsmodHost(&host)
	got := ReadHostState(t.Context(), rt, "podman4")
	want := HostState{BrNetfilterLoaded: true, Global: &runjson.NFCall{BridgeNfCallIptables: 1, BridgeNfCallIp6tables: 1, BridgeNfCallArptables: 1},
		Bridge:  runjson.BridgeFlags{Name: "podman4"},
		Ruleset: runjson.Ruleset{CtRules: true, NatChain: true, RulesetSHA256: runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256([]byte(natRuleset))))}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ReadHostState\n%+v\nwant\n%+v", got, want)
	}
	checkReads(t, append(f.calls(), host...))

	none := hostStateFake(t, "absent\n").runtime()
	none.Host = lsmodHost(&host)
	if got := ReadHostState(t.Context(), none, "podman4"); got.Global != nil || got.Errors != nil {
		t.Errorf("without the settings: global %+v, errors %v; want nil", got.Global, got.Errors)
	}
	broken := hostStateFake(t, "1\n").on("unshare --rootless-netns /usr/sbin/nft", fixed("", exit(1))).runtime()
	broken.Host = lsmodHost(&host)
	if got := ReadHostState(t.Context(), broken, "podman4"); len(got.Errors) != 1 || !strings.HasPrefix(got.Errors[0], "nft list ruleset: ") {
		t.Errorf("errors %q, want the nft read", got.Errors)
	}
}

func TestReadHostStateDocker(t *testing.T) {
	rt, log := dockerHost(func(args []string) (string, error) {
		switch args[0] {
		case "lsmod":
			return lsmodBrNF, nil
		case "sh":
			return "0\n", nil
		case "ip":
			return bridgeLinkJ, nil
		}
		return `{"nftables":[]}`, nil
	})
	if got := ReadHostState(t.Context(), rt, "podman4"); got.Errors != nil || got.Ruleset.CtRules || got.Ruleset.NatChain {
		t.Errorf("ReadHostState = %+v", got)
	}
	if last := (*log)[len(*log)-1]; last != "sudo -n /usr/sbin/nft -j list ruleset" {
		t.Errorf("last host call %q, want nft through sudo -n", last)
	}
	checkReads(t, *log)
}

// checkReads fails for a call of ReadHostState that is not a read.
func checkReads(t *testing.T, calls []string) {
	t.Helper()
	for _, c := range calls {
		r := strings.TrimPrefix(strings.TrimPrefix(c, "unshare --rootless-netns "), "sudo -n ")
		if r != "lsmod" && r != "/usr/sbin/nft -j list ruleset" && r != "ip -d -j link show podman4" &&
			!strings.HasPrefix(r, "sh -c "+catOrAbsent+" sh /proc/sys/net/bridge/bridge-nf-call-") {
			t.Errorf("call %q is not a read", c)
		}
	}
}
