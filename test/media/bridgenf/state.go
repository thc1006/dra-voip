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

package bridgenf

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// State is one bridge netfilter reading of a host.
type State struct {
	BrNetfilterLoaded       bool `json:"brNetfilterLoaded"`
	NFConntrackBridgeLoaded bool `json:"nfConntrackBridgeLoaded"`
	// Global is nil when br_netfilter is not loaded.
	Global *Flags `json:"global"`
	// Bridges maps a bridge name to its flags.
	Bridges map[string]Flags `json:"bridges"`
	// BridgeCtRules is what BridgeCtRules reports: conntrack hooked into
	// the bridge by a rule or an object, whatever the flags say.
	BridgeCtRules bool `json:"bridgeCtRules"`
}

func (f Flags) nonZero(prefix string, names [3]string) []string {
	var out []string
	for i, v := range [3]int{f.IPTables, f.IP6Tables, f.ARPTables} {
		if v != 0 {
			out = append(out, fmt.Sprintf("%s%s is %d", prefix, names[i], v))
		}
	}
	return out
}

// LabOK reports whether bridged frames on the given bridges skip the IP
// layer's hooks and conntrack, and if not, why. br_netfilter not being
// loaded is as good as its global settings at 0. Settings read while lsmod
// lacks the module fail: it may be built in, or loaded between the reads.
func (s State) LabOK(bridges []string) (bool, []string) {
	var why []string
	switch {
	case s.Global != nil && !s.BrNetfilterLoaded:
		why = append(why, "the bridge-nf-call settings exist while lsmod lacks br_netfilter")
		why = append(why, s.Global.nonZero("", globalNames)...)
	case s.Global != nil:
		why = s.Global.nonZero("", globalNames)
	case s.BrNetfilterLoaded:
		why = append(why, "br_netfilter is loaded and its global settings were not read")
	}
	if len(bridges) == 0 {
		why = append(why, "no bridge to check")
	}
	for i, b := range bridges {
		if slices.Contains(bridges[:i], b) {
			why = append(why, "bridge "+b+" is named twice")
		}
		f, ok := s.Bridges[b]
		if !ok {
			why = append(why, "bridge "+b+" was not read")
		}
		why = append(why, f.nonZero(b+" ", [3]string{"nf_call_iptables", "nf_call_ip6tables", "nf_call_arptables"})...)
	}
	if s.BridgeCtRules {
		why = append(why, "a bridge family rule or object uses ct")
	}
	return len(why) == 0, why
}

// Record is s as run.json keeps it, read at at and saved in file: the
// flags of bridges in that order, and whether LabOK passes them.
func (s State) Record(at time.Time, file runjson.ID, bridges []string) runjson.BridgeNetfilter {
	ok, _ := s.LabOK(bridges)
	c := runjson.BridgeNetfilter{At: at.UTC(), BrNetfilterLoaded: s.BrNetfilterLoaded, BridgeCtRules: s.BridgeCtRules,
		NfConntrackBridgeLoaded: s.NFConntrackBridgeLoaded, File: file, OK: ok}
	if g := s.Global; g != nil {
		c.Global = &runjson.NFCall{BridgeNfCallIptables: g.IPTables, BridgeNfCallIp6tables: g.IP6Tables, BridgeNfCallArptables: g.ARPTables}
	}
	for _, n := range bridges {
		f := s.Bridges[n]
		c.Bridges = append(c.Bridges, runjson.BridgeFlags{Name: n, NFCallIptables: f.IPTables, NFCallIp6tables: f.IP6Tables, NFCallArptables: f.ARPTables})
	}
	return c
}

// Changed returns the names of the fields that differ. It sees only net
// changes: a value changed and changed back during a run is missed.
func Changed(before, after State) []string {
	var out []string
	if before.BrNetfilterLoaded != after.BrNetfilterLoaded {
		out = append(out, "BrNetfilterLoaded")
	}
	if before.NFConntrackBridgeLoaded != after.NFConntrackBridgeLoaded {
		out = append(out, "NFConntrackBridgeLoaded")
	}
	if (before.Global == nil) != (after.Global == nil) || before.Global != nil && *before.Global != *after.Global {
		out = append(out, "Global")
	}
	if !maps.Equal(before.Bridges, after.Bridges) {
		out = append(out, "Bridges")
	}
	if before.BridgeCtRules != after.BridgeCtRules {
		out = append(out, "BridgeCtRules")
	}
	return out
}
