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

// The root allowlist only keeps the lab tools from writing a wrong command
// as root. It is no security boundary: the check runs in the same process
// as the caller, the lab host's sudoers allows more, and the libvirt group
// can already define a domain that mounts any path.

package lab

import (
	"fmt"
	"slices"
)

// SudoCall is a command to run as root on the lab host.
type SudoCall struct {
	Argv  []string
	Stdin []byte
}

// fixedRoot are the root commands that take no arguments of their own.
var fixedRoot = [][]string{
	{"nft", "-j", "list", "table", "bridge", "dravoip_lab"},
	{"nft", "-s", "list", "table", "bridge", "dravoip_lab"},
	{"nft", "delete", "table", "bridge", "dravoip_lab"},
	{"nft", "list", "tables"},
	{"nft", "-s", "list", "table", "ip", "libvirt_network"},
	{"nft", "-s", "list", "table", "ip6", "libvirt_network"},
	{"nft", "-s", "list", "ruleset"},
	{"nft", "-j", "list", "ruleset"},
	{"iptables-save"},
	{"ip6tables-save"},
	{"cat", "--", "/sys/kernel/security/apparmor/profiles"},
}

// captureIfaces are the interfaces tcpdump may capture on: the two lab
// bridges and the two taps of each VM.
func captureIfaces() []string {
	ifs := []string{MediaBridge, MgmtBridge}
	for _, vm := range G0b().Names() {
		ifs = append(ifs, MgmtTap(vm), MediaTap(vm))
	}
	return ifs
}

// Sudo returns c as sudo -n -- argv if argv is on the root allowlist, with
// Stdin unchanged.
func Sudo(c SudoCall, stateDir string) (SudoCall, error) {
	if err := allowed(c, stateDir); err != nil {
		return SudoCall{}, fmt.Errorf("not on the root allowlist: %q: %w", c.Argv, err)
	}
	return SudoCall{Argv: append([]string{"sudo", "-n", "--"}, c.Argv...), Stdin: c.Stdin}, nil
}

func allowed(c SudoCall, stateDir string) error {
	a := c.Argv
	if slices.ContainsFunc(fixedRoot, func(f []string) bool { return slices.Equal(f, a) }) {
		return nil
	}
	n := len(a)
	switch {
	case n == 0:
		return fmt.Errorf("empty command")
	case n == 9 && a[0] == "tcpdump" && a[1] == "-i" && slices.Equal(a[3:], []string{"--immediate-mode", "-s", "0", "-U", "-w", "-"}):
		if slices.Contains(captureIfaces(), a[2]) {
			return nil
		}
	}
	return fmt.Errorf("no rule matches")
}
