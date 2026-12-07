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

import "strings"

// LibvirtRulesFile is where a build keeps LibvirtLabRules of the host,
// under builds/<buildID>/host/, for each run to compare with.
const LibvirtRulesFile = "libvirt-rules-lab.txt"

// LibvirtLabRules returns the rules of nft -s list table ip
// libvirt_network that name the lab-mgmt bridge or its prefix, trimmed,
// one per line: the lab's NAT and forwarding, apart from other networks'.
func LibvirtLabRules(nftText string, l Lab) string {
	var b strings.Builder
	for line := range strings.Lines(nftText) {
		if r := strings.TrimSpace(line); strings.Contains(r, `"`+MgmtBridge+`"`) || strings.Contains(r, l.MgmtPrefix.String()) {
			b.WriteString(r + "\n")
		}
	}
	return b.String()
}
