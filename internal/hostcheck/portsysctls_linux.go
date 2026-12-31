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

package hostcheck

import (
	"os"
	"path/filepath"
	"strings"
)

// SysctlDir holds the net.ipv4 sysctls of this network namespace.
const SysctlDir = "/proc/sys/net/ipv4"

// PortSysctls returns ip_local_port_range, ip_local_reserved_ports and
// ip_unprivileged_port_start as read in dir, SysctlDir outside tests.
func PortSysctls(dir string) (local, reserved, unprivileged string, err error) {
	for name, dst := range map[string]*string{"ip_local_port_range": &local,
		"ip_local_reserved_ports": &reserved, "ip_unprivileged_port_start": &unprivileged} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return "", "", "", err
		}
		*dst = strings.TrimSpace(string(b))
	}
	return local, reserved, unprivileged, nil
}
