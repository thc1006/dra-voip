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
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/thc1006/dra-voip/test/media/bridgenf"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// HostStateFiles hold the state of the G0a bridge's netns, read before
// the capture starts and after it stops.
var HostStateFiles = [2]string{"capture/host-state-before.json", "capture/host-state-after.json"}

// HostState is one reading of the netns of the G0a bridge and of the
// host: the host's bridge netfilter modules, the netns's bridge-nf-call
// settings, nil when it has none, the bridge's flags, the netns's
// ruleset, and the host's load and CPU model. On podman, Containers
// counts the running containers of the G0a instance, and DefaultRunning
// those of the default instance when G0a runs in another. Errors say
// which reads failed.
type HostState struct {
	BrNetfilterLoaded       bool                `json:"brNetfilterLoaded"`
	NfConntrackBridgeLoaded bool                `json:"nfConntrackBridgeLoaded"`
	Global                  *runjson.NFCall     `json:"global"`
	Bridge                  runjson.BridgeFlags `json:"bridge"`
	Ruleset                 runjson.Ruleset     `json:"ruleset"`
	Load                    runjson.Load        `json:"load"`
	CPUModel                string              `json:"cpuModel,omitempty"`
	Containers              *runjson.Containers `json:"containers,omitempty"`
	DefaultRunning          *int                `json:"defaultRunning,omitempty"`
	Errors                  []string            `json:"errors,omitempty"`
}

// pressureCPU and loadavg are read for the host's load, cpuinfo for its
// CPU model; tests point them elsewhere.
var pressureCPU, loadavg, cpuinfo = "/proc/pressure/cpu", "/proc/loadavg", "/proc/cpuinfo"

// catOrAbsent prints $1, or "absent" if it does not exist.
const catOrAbsent = `if [ -e "$1" ]; then cat "$1"; else echo absent; fi`

// ReadHostState reads the state of bridge's netns through rt, and def,
// the default libpod instance if rt runs in another, else nil. It only
// reads: G0a records the state its runs had, and one it set would be a
// state no run was measured in.
func ReadHostState(ctx context.Context, rt, def *containers.Runtime, bridge string) HostState {
	var s HostState
	// podman finds commands in its own PATH, which for a user lacks /usr/sbin.
	nft := []string{"/usr/sbin/nft", "-j", "list", "ruleset"}
	if rt.Name == "docker" {
		nft = append([]string{"sudo", "-n"}, nft...)
	}
	type read struct {
		name string
		read func() error
	}
	reads := []read{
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
		{"load", func() (err error) {
			s.Load, err = ReadLoad()
			return err
		}},
		{"cpuinfo", func() (err error) {
			s.CPUModel, err = CPUModel()
			return err
		}},
	}
	if rt.Name == "podman" {
		reads = append(reads, read{"containers", func() error {
			n, internal, err := rt.RunningCounts(ctx)
			s.Containers = &runjson.Containers{Running: n, Internal: internal}
			return err
		}})
	}
	if def != nil {
		reads = append(reads, read{"default instance containers", func() error {
			n, _, err := def.RunningCounts(ctx)
			s.DefaultRunning = &n
			return err
		}})
	}
	for _, r := range reads {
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

// ReadLoad reads some avg10 of the host's CPU pressure and its load
// averages.
func ReadLoad() (runjson.Load, error) {
	var l runjson.Load
	psi, err := os.ReadFile(pressureCPU)
	if err != nil {
		return l, err
	}
	avg, err := os.ReadFile(loadavg)
	if err != nil {
		return l, err
	}
	some, _, _ := strings.Cut(string(psi), "\n")
	f := strings.Fields(string(avg))
	_, err = fmt.Sscanf(some, "some avg10=%g", &l.SomeAvg10)
	if err == nil && len(f) < 3 {
		err = fmt.Errorf("%s: %q has no three load averages", loadavg, avg)
	}
	for i, p := range []*float64{&l.Load1, &l.Load5, &l.Load15} {
		if err == nil {
			*p, err = strconv.ParseFloat(f[i], 64)
		}
	}
	return l, err
}

// CPUModel returns the first model name in the host's /proc/cpuinfo.
func CPUModel() (string, error) {
	b, err := os.ReadFile(cpuinfo)
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(b)) {
		if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "model name" {
			return strings.TrimSpace(v), nil
		}
	}
	return "", fmt.Errorf("%s has no model name", cpuinfo)
}

// bridgeNetfilter returns the g0aBridgeNetfilter record of run directory
// dir from its host state readings and IP counters, or nil if one is
// incomplete or the first is missing. Without the reading after, as in a
// run stopped before its capture, the after fields are nil. docker's
// bridges are in the host's netns.
func bridgeNetfilter(dir string, docker bool) *runjson.G0aBridgeNetfilter {
	var st [2]HostState
	var frag [2]runjson.IPFrag
	after := true
	for i := range 2 {
		s, err := ReadHostStateFile(filepath.Join(dir, HostStateFiles[i]))
		if i == 1 && errors.Is(err, fs.ErrNotExist) {
			after = false
			break
		}
		var snmp []byte
		if err == nil {
			snmp, err = os.ReadFile(filepath.Join(dir, snmpFiles[i]))
		}
		var ip map[string]string
		if err == nil {
			ip, err = ipCounters(snmpFiles[i], snmp)
		}
		var n [6]int64 // in fragCounters' order
		for j, k := range fragCounters {
			if err == nil {
				n[j], err = strconv.ParseInt(ip[k], 10, 64)
			}
		}
		if err != nil {
			return nil
		}
		st[i], frag[i] = s, runjson.IPFrag{ReasmReqds: n[0], ReasmOKs: n[1], ReasmFails: n[2], FragOKs: n[3], FragFails: n[4], FragCreates: n[5]}
	}
	b, a := st[0], st[1]
	g := &runjson.G0aBridgeNetfilter{Netns: "rootless-netns", BrNetfilterLoaded: b.BrNetfilterLoaded,
		NfConntrackBridgeLoaded: b.NfConntrackBridgeLoaded, Global: b.Global, Bridge: b.Bridge,
		Ruleset: runjson.RulesetPair{Before: b.Ruleset}, IPFrag: runjson.IPFragPair{Before: frag[0]},
		Containers: b.Containers, Load: runjson.LoadPair{Before: b.Load}}
	if after {
		g.Ruleset.After, g.IPFrag.After, g.Load.After = &a.Ruleset, &frag[1], &a.Load
	}
	if docker {
		g.Netns = "host"
	}
	return g
}

// recordHostState writes a reading of the bridge's netns to file in the
// run directory. A reading with a failed read is taken once more; what
// still fails stays in the file.
func (s *session) recordHostState(ctx context.Context, file string) error {
	var def *containers.Runtime
	if root, _ := s.rt.Instance(); root != "" {
		def = s.rt.Default()
	}
	st := ReadHostState(ctx, s.rt, def, s.rec.Setup.Bridge)
	if len(st.Errors) > 0 {
		s.logf("record %s: %s; reading again", file, strings.Join(st.Errors, "; "))
		st = ReadHostState(ctx, s.rt, def, s.rec.Setup.Bridge)
	}
	for i, e := range st.Errors {
		st.Errors[i] = s.masked(e)
	}
	return WriteHostState(filepath.Join(s.dir, file), st)
}

// WriteHostState writes s to path as JSON.
func WriteHostState(path string, s HostState) error {
	b, err := encodeHostState(s)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func encodeHostState(s HostState) ([]byte, error) {
	b, err := json.MarshalIndent(s, "", "  ")
	return append(b, '\n'), err
}

// ReadHostStateFile reads a file WriteHostState wrote, and fails if a read
// of that state failed. It takes only what WriteHostState would write
// again byte for byte: a key missing or added would read as clean.
func ReadHostStateFile(path string) (HostState, error) {
	var s HostState
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &s)
	}
	var again []byte
	if err == nil {
		again, err = encodeHostState(s)
	}
	switch {
	case err != nil:
	case !bytes.Equal(again, b):
		err = fmt.Errorf("%s is not as WriteHostState writes it", path)
	case len(s.Errors) > 0:
		err = errors.New(strings.Join(s.Errors, "; "))
	}
	return s, err
}
