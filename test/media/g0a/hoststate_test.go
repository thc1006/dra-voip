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
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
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
func hostStateFake(t *testing.T, sysctl string) *fake { return newFake(t).hostState("podman4", sysctl) }

// hostState adds to f the reads of a host state of bridge, with sysctl
// for each bridge-nf-call setting.
func (f *fake) hostState(bridge, sysctl string) *fake {
	return f.on("unshare --rootless-netns sh -c "+catOrAbsent+" sh /proc/sys/net/bridge/", fixed(sysctl, nil)).
		on("unshare --rootless-netns ip -d -j link show "+bridge, fixed(bridgeLinkJ, nil)).
		on("unshare --rootless-netns /usr/sbin/nft -j list ruleset", fixed(natRuleset, nil)).
		on("network ls --format json", fixed(`[{"name":"podman","internal":false},{"name":"dravoip-g0a","internal":true}]`, nil)).
		on("ps --format json", fixed(`[{"Networks":["dravoip-g0a"]},{"Networks":["podman"]}]`, nil))
}

// hostLoad points the load's files at a CPU pressure of 1.5 and load
// averages 8.22, 6.76 and 10.76, and cpuinfo at two CPUs of cpuModel.
func hostLoad(t *testing.T) {
	dir := t.TempDir()
	old := [3]string{pressureCPU, loadavg, cpuinfo}
	pressureCPU, loadavg, cpuinfo = filepath.Join(dir, "cpu"), filepath.Join(dir, "loadavg"), filepath.Join(dir, "cpuinfo")
	t.Cleanup(func() { pressureCPU, loadavg, cpuinfo = old[0], old[1], old[2] })
	writeFile(t, dir, "cpu", "some avg10=1.50 avg60=0.01 avg300=0.00 total=47324215430\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n")
	writeFile(t, dir, "loadavg", "8.22 6.76 10.76 7/5312 619384\n")
	cpu := "processor\t: %d\nvendor_id\t: AuthenticAMD\nmodel name\t: " + cpuModel + "\nflags\t\t: fpu\n\n"
	writeFile(t, dir, "cpuinfo", fmt.Sprintf(cpu, 0)+fmt.Sprintf(cpu, 1))
}

const cpuModel = "AMD EPYC 7763 64-Core Processor"

// lsmodHost answers lsmod on the host and logs the call in log.
func lsmodHost(log *[]string) func(context.Context, ...string) ([]byte, []byte, error) {
	return func(_ context.Context, args ...string) ([]byte, []byte, error) {
		*log = append(*log, strings.Join(args, " "))
		return []byte(lsmodBrNF), nil, nil
	}
}

func TestReadHostState(t *testing.T) {
	hostLoad(t)
	var host []string
	f := hostStateFake(t, "1\n")
	rt := f.runtime()
	rt.Host = lsmodHost(&host)
	got := ReadHostState(t.Context(), rt, nil, "podman4")
	want := HostState{BrNetfilterLoaded: true, Global: &runjson.NFCall{BridgeNfCallIptables: 1, BridgeNfCallIp6tables: 1, BridgeNfCallArptables: 1},
		Bridge:     runjson.BridgeFlags{Name: "podman4"},
		Ruleset:    runjson.Ruleset{CtRules: true, NatChain: true, RulesetSHA256: runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256([]byte(natRuleset))))},
		Load:       runjson.Load{SomeAvg10: 1.5, Load1: 8.22, Load5: 6.76, Load15: 10.76},
		CPUModel:   cpuModel,
		Containers: &runjson.Containers{Running: 2, Internal: 1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ReadHostState\n%+v\nwant\n%+v", got, want)
	}
	checkReads(t, append(f.calls(), host...))

	none := hostStateFake(t, "absent\n").runtime()
	none.Host = lsmodHost(&host)
	if got := ReadHostState(t.Context(), none, nil, "podman4"); got.Global != nil || got.Errors != nil {
		t.Errorf("without the settings: global %+v, errors %v; want nil", got.Global, got.Errors)
	}
	broken := hostStateFake(t, "1\n").on("unshare --rootless-netns /usr/sbin/nft", fixed("", exit(1))).runtime()
	broken.Host = lsmodHost(&host)
	if got := ReadHostState(t.Context(), broken, nil, "podman4"); len(got.Errors) != 1 || !strings.HasPrefix(got.Errors[0], "nft list ruleset: ") {
		t.Errorf("errors %q, want the nft read", got.Errors)
	}

	// G0a in a libpod instance of its own counts the default one's too.
	def := newFake(t).on("network ls", fixed("[]", nil)).on("ps", fixed(`[{"Networks":[]},{"Networks":[]},{"Networks":[]}]`, nil)).runtime()
	if got := ReadHostState(t.Context(), rt, def, "podman4"); got.DefaultRunning == nil || *got.DefaultRunning != 3 || got.Containers.Running != 2 {
		t.Errorf("containers %+v, default instance %v; want 2 and 3", got.Containers, got.DefaultRunning)
	}
	writeFile(t, filepath.Dir(cpuinfo), "cpuinfo", "processor\t: 0\nfeatures\t: fp asimd\n")
	if got := ReadHostState(t.Context(), rt, nil, "podman4"); len(got.Errors) != 1 || !strings.HasPrefix(got.Errors[0], "cpuinfo: ") {
		t.Errorf("errors %q, want the cpuinfo read", got.Errors)
	}
	loadavg = filepath.Join(t.TempDir(), "none")
	if got := ReadHostState(t.Context(), rt, nil, "podman4"); len(got.Errors) != 2 || !strings.HasPrefix(got.Errors[0], "load: ") {
		t.Errorf("errors %q, want the load read", got.Errors)
	}
}

func TestReadHostStateDocker(t *testing.T) {
	hostLoad(t)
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
	if got := ReadHostState(t.Context(), rt, nil, "podman4"); got.Errors != nil || got.Ruleset.CtRules || got.Ruleset.NatChain || got.Containers != nil {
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
			r != "network ls --format json" && r != "ps --format json" &&
			!strings.HasPrefix(r, "sh -c "+catOrAbsent+" sh /proc/sys/net/bridge/bridge-nf-call-") {
			t.Errorf("call %q is not a read", c)
		}
	}
}

func TestBridgeNetfilterRecord(t *testing.T) {
	before := HostState{BrNetfilterLoaded: true, Global: &runjson.NFCall{BridgeNfCallIptables: 1}, Bridge: runjson.BridgeFlags{Name: "podman4"},
		Ruleset: runjson.Ruleset{RulesetSHA256: runjson.SHA256(strings.Repeat("ab", 32))},
		Load:    runjson.Load{Load1: 1}, Containers: &runjson.Containers{Running: 5, Internal: 5}}
	after := before
	after.Ruleset.CtRules, after.Load.Load1 = true, 2
	r, dir := smokeRunIn(t, func(dir string, _ *EvidenceInput) {
		for i, s := range []HostState{before, after} {
			if err := WriteHostState(filepath.Join(dir, HostStateFiles[i]), s); err != nil {
				t.Fatal(err)
			}
		}
		writeFile(t, dir, snmpFiles[1], snmpReassembled)
	})
	want := &runjson.G0aBridgeNetfilter{Netns: "rootless-netns", BrNetfilterLoaded: true, Global: before.Global, Bridge: before.Bridge,
		Ruleset:    runjson.RulesetPair{Before: before.Ruleset, After: &after.Ruleset},
		IPFrag:     runjson.IPFragPair{After: &runjson.IPFrag{ReasmReqds: 11, ReasmOKs: 3, ReasmFails: 1, FragOKs: 3, FragCreates: 9}},
		Containers: before.Containers, Load: runjson.LoadPair{Before: before.Load, After: &after.Load}}
	if !reflect.DeepEqual(r.G0aBridgeNetfilter, want) {
		t.Errorf("g0aBridgeNetfilter\n%+v\nwant\n%+v", r.G0aBridgeNetfilter, want)
	}
	if err := WriteRunJSON(dir, r); err != nil {
		t.Error(err)
	}

	// A run stopped before its capture has only the reading before it.
	if err := os.Remove(filepath.Join(dir, HostStateFiles[1])); err != nil {
		t.Fatal(err)
	}
	want.Ruleset.After, want.IPFrag.After, want.Load.After = nil, nil, nil
	if r := evidence(t, dir, captureSession()); !reflect.DeepEqual(r.G0aBridgeNetfilter, want) {
		t.Errorf("without the reading after: g0aBridgeNetfilter\n%+v\nwant\n%+v", r.G0aBridgeNetfilter, want)
	}

	after.Errors = []string{"lsmod: exit status 1"}
	if err := WriteHostState(filepath.Join(dir, HostStateFiles[1]), after); err != nil {
		t.Fatal(err)
	}
	if r := evidence(t, dir, captureSession()); r.G0aBridgeNetfilter != nil {
		t.Errorf("g0aBridgeNetfilter %+v from a reading that failed", r.G0aBridgeNetfilter)
	}
	// Keys missing would read as no ct rules and no nat chain.
	writeFile(t, dir, HostStateFiles[1], `{"ruleset": {"rulesetSHA256": "`+strings.Repeat("ab", 32)+`"}, "extra": 1}`)
	if r := evidence(t, dir, captureSession()); r.G0aBridgeNetfilter != nil {
		t.Errorf("g0aBridgeNetfilter %+v from a file WriteHostState did not write", r.G0aBridgeNetfilter)
	}
}

func TestRunRecordsHostState(t *testing.T) {
	hostLoad(t)
	// The first nft read fails, the one after it does not.
	tries := 0
	f := m01Host(t).on("unshare --rootless-netns /usr/sbin/nft -j list ruleset", func([]string) (string, string, error) {
		tries++
		if tries == 1 {
			return "", "", exit(1)
		}
		return natRuleset, "", nil
	})
	dir := runDir(t)
	if _, err := runSession(t.Context(), m01Deps(t, f), topology.G0a(), dir, "r1", m01); err != nil {
		t.Fatal(err)
	}
	for _, name := range HostStateFiles {
		if s, err := ReadHostStateFile(filepath.Join(dir, name)); err != nil || s.Ruleset.RulesetSHA256 == "" {
			t.Errorf("%s: %+v, %v; want a complete reading", name, s, err)
		}
	}
	if tries != 3 {
		t.Errorf("nft read %d times, want 3: twice before, once after", tries)
	}
}
