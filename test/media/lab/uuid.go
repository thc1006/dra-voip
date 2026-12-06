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

// Package lab reads and checks the state of the libvirt lab host and its
// VMs. It changes nothing on them.
package lab

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

// vmNamespace is uuid5(NAMESPACE_URL, "https://github.com/thc1006/dra-voip/lab").
const vmNamespace = "8e2be0e2-8287-5f61-a77f-4f74cf20989d"

var vmNS = func() [16]byte {
	b, err := hex.DecodeString(strings.ReplaceAll(vmNamespace, "-", ""))
	if err != nil {
		panic(err)
	}
	return [16]byte(b)
}()

var vmName = regexp.MustCompile(`^[a-z0-9-]+$`)

// VMUUID returns the fixed libvirt UUID of the lab VM with topology name
// name, such as cp or ua-1: an RFC 9562 version 5 UUID of the name alone.
// libvirt keeps an AppArmor profile per UUID, so a rebuilt or upgraded lab
// reuses each VM's file instead of adding one.
func VMUUID(name string) (string, error) {
	if !vmName.MatchString(name) {
		return "", fmt.Errorf("lab VM name %q does not match %s", name, vmName)
	}
	return uuid5(vmNS, name), nil
}

func uuid5(ns [16]byte, name string) string {
	sum := sha1.Sum(append(ns[:], name...))
	u := sum[:16]
	u[6] = u[6]&0x0f | 0x50 // version 5
	u[8] = u[8]&0x3f | 0x80 // RFC 9562 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", u[:4], u[4:6], u[6:8], u[8:10], u[10:])
}
