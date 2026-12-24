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

package helmtest

// AdminUse is a use of a verb that the roles dra-voip-admin grant: Perm is
// "group/resource verb", core for "", and User is cli:SUBCOMMAND of
// dra-voip-plan, doc:SECTION of docs/operations.md, help:SUBCOMMAND for a
// step its usage asks for, or unused.
type AdminUse struct {
	Perm string
	User string
}

// AdminUses lists one use of each kind for each verb.
var AdminUses = []AdminUse{
	{"dra.voip/endpointownerships get", "cli:retire"},
	{"dra.voip/endpointownerships get", "doc:retiring-a-block"},
	{"dra.voip/endpointownerships list", "cli:enroll"},
	{"dra.voip/endpointownerships list", "doc:what-to-look-at"},
	{"dra.voip/endpointownerships create", "cli:enroll"},
	{"dra.voip/endpointownerships update", "cli:reenroll"},
	{"dra.voip/relayepochs get", "unused"},
	{"dra.voip/relayepochs list", "cli:transfer"},
	{"dra.voip/relayepochs list", "doc:maintenance-of-a-node-with-relays"},
	{"dra.voip/relayepochs delete", "unused"},
	{"dra.voip/blockquarantines get", "unused"},
	{"dra.voip/blockquarantines list", "doc:what-to-look-at"},
	{"dra.voip/blockquarantines delete", "unused"},
	{"dra.voip/holderreleases get", "cli:clear-holder"},
	{"dra.voip/holderreleases list", "unused"},
	{"dra.voip/holderreleases watch", "unused"},
	{"dra.voip/holderreleases create", "cli:clear-holder"},
	{"dra.voip/holderreleases delete", "help:clear-holder"},
	{"dra.voip/relaydrains get", "unused"},
	{"dra.voip/relaydrains list", "doc:maintenance-of-a-node-with-relays"},
	{"dra.voip/relaydrains watch", "unused"},
	{"dra.voip/relaydrains create", "doc:maintenance-of-a-node-with-relays"},
	{"dra.voip/relaydrains update", "unused"},
	{"dra.voip/relaydrains delete", "doc:maintenance-of-a-node-with-relays"},
	{"dra.voip/relays get", "unused"},
	{"dra.voip/relays list", "doc:upgrading-from-voip-relays"},
	{"dra.voip/relays watch", "unused"},
	{"dra.voip/relays create", "doc:upgrading-from-voip-relays"},
	{"dra.voip/relays delete", "unused"},
	{"dra.voip/setauthorities get", "cli:add-block"},
	{"dra.voip/setauthorities list", "cli:add-block"},
	{"dra.voip/setauthorities watch", "unused"},
	{"dra.voip/setauthorities create", "cli:add-block"},
	{"dra.voip/setauthorities update", "cli:retire"},
	{"dra.voip/controlterms get", "doc:reopening-kamailio-after-its-executor-closed-it"},
	{"dra.voip/controlterms update", "doc:reopening-kamailio-after-its-executor-closed-it"},
	{"core/nodes get", "cli:enroll"},
	{"core/nodes get", "doc:transferring-an-address-to-a-new-machine"},
	{"core/nodes list", "cli:preflight"},
	{"core/pods list", "cli:transfer"},
	{"core/pods list", "doc:what-to-look-at"},
	{"apps/daemonsets list", "cli:postinstall-check"},
	{"resource.k8s.io/resourceclaims list", "cli:transfer"},
	{"core/events list", "cli:reenroll"},
}
