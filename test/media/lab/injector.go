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

import "net/netip"

// The injection point is a network namespace on the lab host whose veth
// is a lab-media tap of its own, with no anti-spoofing rule, so that a
// capture tells the frames it injects from a UA's.
const (
	InjectorNetns = DomainPrefix + "injector"
	InjectorTap   = "lm-injector"
)

// InjectorUp returns the commands that make the injection point, as root:
// the namespace, the veth with the address l.Injector on media0 inside, as
// a VM has it, and the tap on lab-media. ip would make /run/netns with
// labctl's umask, 077, and a user could then not see the namespace.
func (l Lab) InjectorUp() [][]string {
	return [][]string{
		{"install", "-d", "-m", "0755", "/run/netns"},
		{"ip", "netns", "add", InjectorNetns},
		{"ip", "link", "add", InjectorTap, "type", "veth", "peer", "name", "media0", "address", mac(0x4d, l.Injector), "netns", InjectorNetns},
		{"ip", "-n", InjectorNetns, "addr", "add", netip.PrefixFrom(l.Injector, l.MediaPrefix.Bits()).String(), "dev", "media0"},
		{"ip", "-n", InjectorNetns, "link", "set", "media0", "up"},
		{"ip", "link", "set", InjectorTap, "master", MediaBridge, "up"},
	}
}

// InjectorDown are the commands that remove the injection point. The veth
// goes first: a deleted namespace frees its veth only later.
func InjectorDown() [][]string {
	return [][]string{{"ip", "link", "delete", InjectorTap}, {"ip", "netns", "delete", InjectorNetns}}
}

// InjectorExec returns argv run in the injection point.
func InjectorExec(argv ...string) []string {
	return append([]string{"ip", "netns", "exec", InjectorNetns}, argv...)
}
