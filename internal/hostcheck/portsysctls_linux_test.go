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
	"errors"
	"io/fs"
	"path/filepath"
	"testing"
)

func TestPortSysctls(t *testing.T) {
	dir := t.TempDir()
	if _, _, _, err := PortSysctls(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no sysctls: %v", err)
	}
	writeFile(t, filepath.Join(dir, "ip_local_port_range"), "32768\t60999\n")
	writeFile(t, filepath.Join(dir, "ip_local_reserved_ports"), "\n")
	writeFile(t, filepath.Join(dir, "ip_unprivileged_port_start"), "1024\n")
	local, reserved, unprivileged, err := PortSysctls(dir)
	if err != nil || local != "32768\t60999" || reserved != "" || unprivileged != "1024" {
		t.Errorf("PortSysctls = %q, %q, %q, %v", local, reserved, unprivileged, err)
	}
}
