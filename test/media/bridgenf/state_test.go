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
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

var labBridges = []string{"lab-media", "lab-mgmt"}

// unloaded is a host without br_netfilter and with both lab bridges at 0.
func unloaded() State {
	return State{Bridges: map[string]Flags{"lab-media": {}, "lab-mgmt": {}}}
}

func TestLabOK(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*State)
		ok     bool
		reason string
	}{
		"not loaded":           {func(*State) {}, true, ""},
		"loaded, all 0":        {func(s *State) { s.BrNetfilterLoaded, s.Global = true, &Flags{} }, true, ""},
		"loaded, iptables 1":   {func(s *State) { s.BrNetfilterLoaded, s.Global = true, &Flags{IPTables: 1} }, false, "bridge-nf-call-iptables is 1"},
		"loaded, arp 1":        {func(s *State) { s.BrNetfilterLoaded, s.Global = true, &Flags{ARPTables: 1} }, false, "bridge-nf-call-arptables is 1"},
		"loaded, unread":       {func(s *State) { s.BrNetfilterLoaded = true }, false, "br_netfilter"},
		"built in, iptables 1": {func(s *State) { s.Global = &Flags{IPTables: 1} }, false, "bridge-nf-call-iptables is 1"},
		"bridge ip6tables 1":   {func(s *State) { s.Bridges["lab-media"] = Flags{IP6Tables: 1} }, false, "lab-media nf_call_ip6tables is 1"},
		"no lab-mgmt":          {func(s *State) { delete(s.Bridges, "lab-mgmt") }, false, "lab-mgmt"},
		"ct rules":             {func(s *State) { s.BridgeCtRules = true }, false, "rule or object uses ct"},
		"conntrack bridge":     {func(s *State) { s.NFConntrackBridgeLoaded = true }, true, ""},
		"other bridge 1":       {func(s *State) { s.Bridges["virbr0"] = Flags{IPTables: 1} }, true, ""},
		"unloaded, read as 0":  {func(s *State) { s.Global = &Flags{} }, false, "lsmod"},
	} {
		s := unloaded()
		tc.change(&s)
		ok, reasons := s.LabOK(labBridges)
		hasReason := slices.ContainsFunc(reasons, func(r string) bool { return strings.Contains(r, tc.reason) })
		if ok != tc.ok || ok != (len(reasons) == 0) || (!ok && !hasReason) {
			t.Errorf("%s: LabOK = %v, %q; want %v with %q", name, ok, reasons, tc.ok, tc.reason)
		}
	}
	if ok, reasons := unloaded().LabOK(nil); ok {
		t.Errorf("no bridges: LabOK = true, %q; want false", reasons)
	}
	if ok, reasons := unloaded().LabOK([]string{"lab-media", "lab-media"}); ok {
		t.Errorf("same bridge twice: LabOK = true, %q; want false", reasons)
	}
}

func TestChanged(t *testing.T) {
	loaded := unloaded()
	loaded.BrNetfilterLoaded, loaded.Global = true, &Flags{}
	if got := Changed(unloaded(), loaded); !slices.Equal(got, []string{"BrNetfilterLoaded", "Global"}) {
		t.Errorf("module loaded: Changed = %q; want BrNetfilterLoaded, Global", got)
	}
	again := unloaded()
	again.BrNetfilterLoaded, again.Global = true, &Flags{}
	if got := Changed(loaded, again); len(got) != 0 {
		t.Errorf("same state: Changed = %q; want none", got)
	}
	for field, change := range map[string]func(*State){
		"Global":                  func(s *State) { s.Global = &Flags{IP6Tables: 1} },
		"Bridges":                 func(s *State) { s.Bridges["lab-mgmt"] = Flags{ARPTables: 1} },
		"BridgeCtRules":           func(s *State) { s.BridgeCtRules = true },
		"NFConntrackBridgeLoaded": func(s *State) { s.NFConntrackBridgeLoaded = true },
	} {
		after := unloaded()
		after.BrNetfilterLoaded, after.Global = true, &Flags{}
		change(&after)
		if got := Changed(loaded, after); !slices.Equal(got, []string{field}) {
			t.Errorf("%s changed: Changed = %q; want %s", field, got, field)
		}
	}
}

func TestRecord(t *testing.T) {
	s := unloaded()
	s.BrNetfilterLoaded, s.Global = true, &Flags{IP6Tables: 1}
	s.Bridges["lab-mgmt"] = Flags{ARPTables: 1}
	at := time.Date(2026, 12, 10, 22, 0, 0, 0, time.FixedZone("CST", 8*3600))
	want := runjson.BridgeNetfilter{At: at.UTC(), BrNetfilterLoaded: true, Global: &runjson.NFCall{BridgeNfCallIp6tables: 1},
		Bridges: []runjson.BridgeFlags{{Name: "lab-media"}, {Name: "lab-mgmt", NFCallArptables: 1}}, File: "bn"}
	if got := s.Record(at, "bn", labBridges); !reflect.DeepEqual(got, want) {
		t.Errorf("Record: %+v, want %+v", got, want)
	}
	if got := unloaded().Record(at, "bn", labBridges); !got.OK || got.Global != nil || len(got.Bridges) != 2 {
		t.Errorf("Record of a host without br_netfilter: %+v", got)
	}
}
