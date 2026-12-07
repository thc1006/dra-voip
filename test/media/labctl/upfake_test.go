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

package labctl

import (
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

const virshVersion = "Compiled against library: libvirt 11.3.0\nUsing library: libvirt 11.3.0\n" +
	"Using API: QEMU 11.3.0\nRunning hypervisor: QEMU 10.0.13\n"

// errExit is a command that ran and failed.
var errExit = &lab.ExitError{Code: 1, Stderr: "failed"}

// newHostReads makes h a lab host fit for a build: every read of
// ReadHostState answers from h.out. Tests change single entries.
func newHostReads(t *testing.T, h *fakeHost) {
	t.Helper()
	h.tables = []string{"table inet host_firewall", "table ip libvirt_network", "table ip6 libvirt_network"}
	h.out[sudoKey("nft", "-s", "list", "ruleset")] = "table inet host_firewall {\n}\n"
	h.out["ip rule"] = "0:\tfrom all lookup local\n5270:\tfrom all lookup 52\n32766:\tfrom all lookup main\n"
	h.out["ip -j route show table 52"] = `[{"dst":"100.64.0.0/10","dev":"tailscale0","flags":[]}]`
	h.out[virshKey("version")] = virshVersion
	h.out["apt-mark showhold"] = "kubeadm\nkubectl\nkubelet\n"
	h.appArmor["TEMPLATE.qemu"] = "profile template\n"
	h.qemu["networks/default.xml"] = "f <network/>"
}

// The host reads of up change nothing.
func init() {
	readOnly = append(readOnly, "ip rule", "ip -j route ", virshKey("version"), "apt-mark showhold")
}
