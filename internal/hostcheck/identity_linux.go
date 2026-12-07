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
	"fmt"
	"os"
	"strings"
)

var (
	// PID 1's view, which the kubelet shares: kind replaces the file in its
	// node containers, and a Pod gets a sysfs of its own.
	productUUIDPath = "/proc/1/root/sys/class/dmi/id/product_uuid"
	bootIDPath      = "/proc/sys/kernel/random/boot_id"
)

// ProductUUID returns the machine's product_uuid as the kubelet sees it.
func ProductUUID() (string, error) {
	return readUUID(productUUIDPath)
}

// BootID returns the kernel's boot ID.
func BootID() (string, error) {
	return readUUID(bootIDPath)
}

func readUUID(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	s := strings.TrimSuffix(string(b), "\n")
	if !isUUID(s) {
		return "", fmt.Errorf("hostcheck: %s holds %q, not a lowercase UUID", path, b)
	}
	return s, nil
}

// isUUID reports whether s is a UUID in lowercase canonical form.
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := range len(s) {
		switch c := s[i]; i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
	}
	return true
}
