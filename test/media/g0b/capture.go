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

package g0b

import (
	"os/exec"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// CaptureIfaces are the lab host interfaces a run captures: the media
// bridge, which g0a.Analyze reads, then each VM's media tap.
func CaptureIfaces(l lab.Lab) []string {
	ifs := []string{lab.MediaBridge}
	for _, vm := range l.Names() {
		ifs = append(ifs, lab.MediaTap(vm))
	}
	return ifs
}

// HostTcpdump captures on the lab host as sudo -n -- tcpdump, from the root
// allowlist. The capture holds that sudo process and stops it with SIGINT,
// which sudo passes on to tcpdump. No -p: a bridge hands the host the
// unicast it forwards between ports only in promiscuous mode.
func HostTcpdump(stateDir string) g0a.Tcpdump {
	return g0a.Tcpdump{Ready: g0a.ReadyListening, Command: func(iface string) *exec.Cmd {
		c, err := lab.Sudo(lab.SudoCall{Argv: []string{"tcpdump", "-i", iface, "--immediate-mode", "-s", "0", "-U", "-w", "-"}}, stateDir)
		if err != nil {
			cmd := exec.Command("sudo")
			cmd.Err = err // Start fails with it
			return cmd
		}
		return exec.Command(c.Argv[0], c.Argv[1:]...)
	}}
}
