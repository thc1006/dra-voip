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
	"net/netip"
	"strings"
	"testing"
)

const wantLabTable = `table bridge dravoip_lab {}
delete table bridge dravoip_lab
table bridge dravoip_lab {
	chain pre {
		type filter hook prerouting priority 0; policy accept;
		iifname "lm-probe" ether type 0x88b5 counter comment "dravoip:probe"
		iifname "lm-ua-1" ether type arp arp saddr ip 192.0.2.11 accept
		iifname "lm-ua-1" ether type ip ip saddr 192.0.2.11 accept
		iifname "lm-ua-1" counter drop comment "dravoip:spoof-lm-ua-1"
		iifname "lm-ua-2" ether type arp arp saddr ip 192.0.2.12 accept
		iifname "lm-ua-2" ether type ip ip saddr 192.0.2.12 accept
		iifname "lm-ua-2" counter drop comment "dravoip:spoof-lm-ua-2"
	}
	chain post {
		type filter hook postrouting priority 0; policy accept;
	}
}
`

var labConfig = TableConfig{
	UATaps: []Tap{
		{Name: "lm-ua-1", IP: netip.MustParseAddr("192.0.2.11")},
		{Name: "lm-ua-2", IP: netip.MustParseAddr("192.0.2.12")},
	},
	ProbeTap: "lm-probe",
}

func TestLabTable(t *testing.T) {
	got := LabTable(labConfig)
	if got != wantLabTable {
		t.Errorf("LabTable:\n%s\nwant:\n%s", got, wantLabTable)
	}
	for _, hook := range []string{"hook prerouting", "hook postrouting"} {
		if strings.Count(got, hook) != 1 {
			t.Errorf("LabTable has %d %q; want 1", strings.Count(got, hook), hook)
		}
	}
	for _, tap := range []string{`"lm-ua-1"`, `"lm-ua-2"`} {
		if n := strings.Count(got, "iifname "+tap+" "); n != 3 {
			t.Errorf("%s has %d rules; want 3", tap, n)
		}
	}
}
