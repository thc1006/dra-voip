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
// "group/resource verb[ name]", core for "", and User is cli:SUBCOMMAND of
// dra-voip-plan, doc:SECTION of docs/operations.md, or help:SUBCOMMAND for
// a step its usage asks for.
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
	{"dra.voip/addresspartitions get", "cli:add-block"},
	{"dra.voip/addresspartitions create", "cli:add-block"},
	{"dra.voip/addresspartitions update", "cli:release-range"},
	{"dra.voip/relayepochs list", "cli:transfer"},
	{"dra.voip/relayepochs list", "doc:maintenance-of-a-node-with-relays"},
	{"dra.voip/relayepochs list", "doc:retiring-a-block"},
	{"dra.voip/blockquarantines list", "doc:what-to-look-at"},
	{"dra.voip/holderreleases get", "cli:clear-holder"},
	{"dra.voip/holderreleases create", "cli:clear-holder"},
	{"dra.voip/holderreleases delete", "help:clear-holder"},
	{"dra.voip/holderreleases delete", "doc:clearing-a-claim-that-kubelet-never-unprepares"},
	{"dra.voip/relaydrains list", "doc:maintenance-of-a-node-with-relays"},
	{"dra.voip/relaydrains get", "cli:drain"},
	{"dra.voip/relaydrains get", "doc:maintenance-of-a-node-with-relays"},
	{"dra.voip/relaydrains create", "cli:drain"},
	{"dra.voip/relaydrains update", "cli:end-calls"},
	{"dra.voip/relaydrains delete", "doc:maintenance-of-a-node-with-relays"},
	{"dra.voip/relays list", "doc:upgrading-from-voip-relays"},
	{"dra.voip/relays create", "doc:upgrading-from-voip-relays"},
	{"dra.voip/setauthorities get", "cli:add-block"},
	{"dra.voip/setauthorities get", "doc:retiring-a-block"},
	{"dra.voip/setauthorities list", "cli:add-block"},
	{"dra.voip/setauthorities list", "doc:reopening-kamailio-after-its-executor-closed-it"},
	{"dra.voip/setauthorities create", "cli:add-block"},
	{"dra.voip/setauthorities update", "cli:retire"},
	{"dra.voip/setauthorities update", "doc:retiring-a-block"},
	{"dra.voip/setauthorities delete", "doc:retiring-a-block"},
	{"dra.voip/controlterms get", "doc:reopening-kamailio-after-its-executor-closed-it"},
	{"dra.voip/controlterms list", "doc:what-to-look-at"},
	{"dra.voip/controlterms update", "doc:reopening-kamailio-after-its-executor-closed-it"},
	{"core/nodes get", "cli:enroll"},
	{"core/nodes get", "doc:transferring-an-address-to-a-new-machine"},
	{"core/nodes list", "cli:preflight"},
	{"core/pods list", "cli:transfer"},
	{"core/pods list", "doc:what-to-look-at"},
	{"apps/daemonsets list", "cli:postinstall-check"},
	{"core/configmaps get voip-relays-ledger", "cli:postinstall-check"},
	{"resource.k8s.io/resourceclaimtemplates get relay-endpoint", "cli:postinstall-check"},
	{"resource.k8s.io/resourceclaims list", "cli:transfer"},
	{"core/events list", "cli:reenroll"},
	{"authentication.k8s.io/selfsubjectreviews create", "cli:drain"},
}
