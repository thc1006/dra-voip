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
	"errors"
	"io/fs"
	"strings"
	"testing"
)

func TestParseLsmod(t *testing.T) {
	for _, tc := range []struct {
		text             string
		brNF, nfctBridge bool
	}{
		{"Module                  Size  Used by\nbr_netfilter           32768  0\nbridge                421888  1 br_netfilter\n", true, false},
		{"Module                  Size  Used by\nnf_conntrack_bridge    16384  0\nbridge                421888  1 nf_conntrack_bridge\n", false, true},
		{"Module                  Size  Used by\nbr_netfilter_x         16384  0\nbridge                421888  1 br_netfilter\n", false, false},
		{"Module                  Size  Used by\nbr_netfilter           32768  0\nnf_conntrack_bridge    16384  0\n", true, true},
		{"", false, false},
	} {
		if brNF, nfct := ParseLsmod(tc.text); brNF != tc.brNF || nfct != tc.nfctBridge {
			t.Errorf("ParseLsmod(%q) = %v, %v; want %v, %v", tc.text, brNF, nfct, tc.brNF, tc.nfctBridge)
		}
	}
}

// files reads from a map, as /proc/sys/net/bridge would.
func files(m map[string]string) func(string) ([]byte, error) {
	return func(name string) ([]byte, error) {
		v, ok := m[name]
		if !ok {
			return nil, fs.ErrNotExist
		}
		return []byte(v), nil
	}
}

func TestReadGlobal(t *testing.T) {
	got, err := ReadGlobal(files(map[string]string{
		"bridge-nf-call-iptables":  "1\n",
		"bridge-nf-call-ip6tables": "0\n",
		"bridge-nf-call-arptables": "12\n",
	}))
	if want := (Flags{IPTables: 1, IP6Tables: 0, ARPTables: 12}); err != nil || got == nil || *got != want {
		t.Errorf("ReadGlobal = %v, %v; want %+v", got, err, want)
	}
}

func TestReadGlobalAbsent(t *testing.T) {
	if got, err := ReadGlobal(files(nil)); got != nil || err != nil {
		t.Errorf("module not loaded: ReadGlobal = %v, %v; want nil, nil", got, err)
	}
	for name, m := range map[string]map[string]string{
		"one present":  {"bridge-nf-call-iptables": "0\n"},
		"two present":  {"bridge-nf-call-iptables": "0\n", "bridge-nf-call-arptables": "0\n"},
		"not a number": {"bridge-nf-call-iptables": "on\n", "bridge-nf-call-ip6tables": "0\n", "bridge-nf-call-arptables": "0\n"},
	} {
		if got, err := ReadGlobal(files(m)); err == nil {
			t.Errorf("%s: ReadGlobal = %v, nil; want an error", name, got)
		}
	}
	failing := func(string) ([]byte, error) { return nil, errors.New("podman unshare failed") }
	if got, err := ReadGlobal(failing); err == nil {
		t.Errorf("read error: ReadGlobal = %v, nil; want an error", got)
	}
}

const linkJSON = `[{"ifindex":5,"ifname":"lab-media","flags":["BROADCAST","MULTICAST","UP","LOWER_UP"],"mtu":1500,` +
	`"linkinfo":{"info_kind":"bridge","info_data":{"forward_delay":1500,"stp_state":0,"priority":32768,` +
	`"nf_call_iptables":1,"nf_call_ip6tables":0,"nf_call_arptables":0,"multicast_snooping":1}}}]`

func TestParseLink(t *testing.T) {
	name, got, err := ParseLink([]byte(linkJSON))
	if want := (Flags{IPTables: 1}); err != nil || name != "lab-media" || got != want {
		t.Errorf("ParseLink = %q, %+v, %v; want lab-media, %+v", name, got, err, want)
	}
	for what, doc := range map[string]string{
		"veth":       strings.Replace(linkJSON, `"info_kind":"bridge"`, `"info_kind":"veth"`, 1),
		"no flag":    strings.Replace(linkJSON, `"nf_call_arptables":0,`, "", 1),
		"no link":    `[]`,
		"two links":  "[" + linkJSON[1:len(linkJSON)-1] + "," + linkJSON[1:],
		"no details": `[{"ifindex":5,"ifname":"lab-media"}]`,
		"not JSON":   `lab-media: <BROADCAST>`,
	} {
		if n, f, err := ParseLink([]byte(doc)); err == nil {
			t.Errorf("%s: ParseLink = %q, %+v, nil; want an error", what, n, f)
		}
	}
}
