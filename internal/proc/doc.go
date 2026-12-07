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

// Package proc identifies a process by pidfd and checks the namespaces and
// cgroup it runs in.
package proc

// NetNSRef names a network namespace by the device and inode of its file.
type NetNSRef struct {
	Dev, Ino uint64
}

// NetNSMode is how the network namespace of a process is read.
type NetNSMode int

const (
	NetNSIoctl NetNSMode = iota + 1 // PIDFD_GET_NET_NAMESPACE, Linux 6.11 and later
	NetNSProc                       // /proc/<pid>/ns/net, then a check that the pidfd is alive
)

func (m NetNSMode) String() string {
	switch m {
	case NetNSIoctl:
		return "ioctl"
	case NetNSProc:
		return "proc"
	}
	return "unknown"
}
