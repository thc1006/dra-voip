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

// Package labfiles holds the files that lab tools write to the lab host and
// its VMs.
package labfiles

import "embed"

// Files are the embedded files, by their path under hack/lab.
//
//go:embed libvirt-network-empty.nft vm/install.sh vm/containerd.service vm/etcd.sh
var Files embed.FS

// VMFiles are the files that cloud-init writes into a lab VM.
type VMFiles struct {
	Install, ContainerdUnit []byte
}

// Load reads the VM files.
func Load() (VMFiles, error) {
	install, err := Files.ReadFile("vm/install.sh")
	if err != nil {
		return VMFiles{}, err
	}
	unit, err := Files.ReadFile("vm/containerd.service")
	if err != nil {
		return VMFiles{}, err
	}
	return VMFiles{Install: install, ContainerdUnit: unit}, nil
}

// EmptyLibvirtTable returns the text that nft -s list table ip
// libvirt_network prints when no libvirt network is active, after a leading
// comment.
func EmptyLibvirtTable() ([]byte, error) {
	return Files.ReadFile("libvirt-network-empty.nft")
}
