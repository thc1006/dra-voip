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

package nftcount

// Table is the inet table that holds dra-voip's rules and counters.
const Table = "dravoip"

// MediaCounter names the counter of the media packets of block device.
func MediaCounter(device string) string { return "media-" + device }

// GateCounter names the counter of the packets to block device's
// gateIngress from another source than Kamailio, which are dropped.
func GateCounter(device string) string { return "gate-" + device }

// The counters of the access rules to the relays' backend ports: what
// the relays' user sends there, the connections that other users try,
// and what a listener of another user sends from there.
const (
	BackendRelay    = "backend-relay"
	BackendSyn      = "backend-syn"
	BackendListener = "backend-listener"
)
