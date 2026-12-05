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
	"fmt"
	"net/netip"
	"strings"
)

// Tap is a UA VM's tap and the only source address it may send from.
type Tap struct {
	Name string
	IP   netip.Addr
}

// TableConfig names the taps of the lab's bridge table.
type TableConfig struct {
	UATaps []Tap
	// ProbeTap is where the frame that proves the counter works comes in.
	ProbeTap string
}

// LabTable returns an nft -f script that replaces table bridge dravoip_lab
// and no other table. Rules match taps by name, since iif and oif bind the
// ifindex at load time and a recreated tap gets a new one.
func LabTable(c TableConfig) string {
	var b strings.Builder
	b.WriteString("table bridge dravoip_lab {}\ndelete table bridge dravoip_lab\n")
	b.WriteString("table bridge dravoip_lab {\n\tchain pre {\n\t\ttype filter hook prerouting priority 0; policy accept;\n")
	// 0x88b5 is the IEEE 802 local experimental EtherType. The probe rule
	// comes first so that no drop rule can hide it.
	fmt.Fprintf(&b, "\t\tiifname \"%s\" ether type 0x88b5 counter comment \"dravoip:probe\"\n", c.ProbeTap)
	for _, t := range c.UATaps {
		fmt.Fprintf(&b, "\t\tiifname \"%s\" ether type arp arp saddr ip %s accept\n", t.Name, t.IP)
		fmt.Fprintf(&b, "\t\tiifname \"%s\" ether type ip ip saddr %s accept\n", t.Name, t.IP)
		fmt.Fprintf(&b, "\t\tiifname \"%s\" counter drop comment \"dravoip:spoof-%s\"\n", t.Name, t.Name)
	}
	b.WriteString("\t}\n\tchain post {\n\t\ttype filter hook postrouting priority 0; policy accept;\n\t}\n}\n")
	return b.String()
}
