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

import "testing"

func TestLibvirtLabRules(t *testing.T) {
	const table = `table ip libvirt_network {
	chain forward {
		type filter hook forward priority filter; policy accept;
		counter jump guest_cross
	}
	chain guest_output {
		ip saddr 10.78.0.0/24 iif "lab-mgmt" counter accept
		iif "virbr0" counter reject
	}
	chain guest_nat {
		ip saddr 10.78.0.0/24 ip daddr != 10.78.0.0/24 counter masquerade
		ip saddr 192.168.122.0/24 counter masquerade
	}
	chain guest_input {
		oif "lab-mgmt" ct state established,related counter accept
	}
}
`
	want := `ip saddr 10.78.0.0/24 iif "lab-mgmt" counter accept
ip saddr 10.78.0.0/24 ip daddr != 10.78.0.0/24 counter masquerade
oif "lab-mgmt" ct state established,related counter accept
`
	if got := LibvirtLabRules(table, G0b()); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if got := LibvirtLabRules("table ip libvirt_network {\n}\n", G0b()); got != "" {
		t.Errorf("a table without lab rules gives %q", got)
	}
}
