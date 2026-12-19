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

// Capability is a capability dra-voip-node needs: its name without CAP_,
// as a Pod's securityContext writes it, and its number.
type Capability struct {
	Name string
	Bit  int
}

// Capabilities are the capabilities dra-voip-node needs, in the order the
// chart's DaemonSet adds them.
var Capabilities = []Capability{{"CHOWN", 0}, {"DAC_READ_SEARCH", 2}, {"FOWNER", 3}, {"KILL", 5}, {"NET_ADMIN", 12},
	{"SETGID", 6}, {"SETUID", 7}, {"SYS_PTRACE", 19}}
