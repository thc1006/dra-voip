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

package chart

import (
	"cmp"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	rbacv1 "k8s.io/api/rbac/v1"

	"github.com/thc1006/dra-voip/deployments/helm/dra-voip/helmtest"
)

// grants returns what each ServiceAccount may do by namespace, "" for the
// whole cluster, as "group/resource verb[ name]" with core for "".
func grants(t *testing.T, objs []object) map[string]map[string][]string {
	t.Helper()
	roles := map[string][]rbacv1.PolicyRule{}
	for _, o := range objs {
		if o.kind == "ClusterRole" || o.kind == "Role" {
			var r rbacv1.ClusterRole
			decode(t, o, &r)
			for k := range r.Labels {
				if strings.HasPrefix(k, "rbac.authorization.k8s.io/aggregate-to-") {
					t.Errorf("%s %s aggregates into %s", o.kind, o.name, k)
				}
			}
			if r.AggregationRule != nil {
				t.Errorf("%s %s aggregates other roles", o.kind, o.name)
			}
			roles[o.kind+"/"+o.namespace+"/"+o.name] = r.Rules
		}
	}
	out := map[string]map[string][]string{}
	for _, o := range objs {
		if o.kind != "ClusterRoleBinding" && o.kind != "RoleBinding" {
			continue
		}
		var b rbacv1.RoleBinding
		decode(t, o, &b)
		key := b.RoleRef.Kind + "//" + b.RoleRef.Name
		if b.RoleRef.Kind == "Role" {
			key = "Role/" + o.namespace + "/" + b.RoleRef.Name
		}
		rules, ok := roles[key]
		if !ok {
			t.Errorf("%s %s/%s binds missing %s", o.kind, o.namespace, o.name, key)
		}
		for _, s := range b.Subjects {
			if s.Kind != "ServiceAccount" {
				t.Errorf("%s %s/%s binds %s %s", o.kind, o.namespace, o.name, s.Kind, s.Name)
			}
			id := s.Namespace + "/" + s.Name
			if out[id] == nil {
				out[id] = map[string][]string{}
			}
			for _, r := range rules {
				if len(r.NonResourceURLs) > 0 || len(r.APIGroups) == 0 || len(r.Resources) == 0 || len(r.Verbs) == 0 {
					t.Errorf("%s %s/%s binds a rule that is not a resource rule: %+v", o.kind, o.namespace, o.name, r)
				}
				out[id][o.namespace] = append(out[id][o.namespace], expand(r)...)
			}
		}
	}
	for _, scopes := range out {
		for ns, ps := range scopes {
			slices.Sort(ps)
			scopes[ns] = slices.Compact(ps)
		}
	}
	return out
}

// expand returns what rule grants, as "group/resource verb[ name]" with
// core for "".
func expand(rule rbacv1.PolicyRule) []string {
	var out []string
	for _, g := range rule.APIGroups {
		for _, res := range rule.Resources {
			for _, v := range rule.Verbs {
				p := cmp.Or(g, "core") + "/" + res + " " + v
				if len(rule.ResourceNames) == 0 {
					out = append(out, p)
				}
				for _, n := range rule.ResourceNames {
					out = append(out, p+" "+n)
				}
			}
		}
	}
	return out
}

// perms expands "group/resource verb,verb[ name]" into one grant per verb.
func perms(specs ...string) []string {
	var out []string
	for _, spec := range specs {
		f := strings.Fields(spec)
		for v := range strings.SplitSeq(f[1], ",") {
			out = append(out, strings.Join(append([]string{f[0], v}, f[2:]...), " "))
		}
	}
	slices.Sort(out)
	return out
}

// TestRBACExact compares every grant with the design's table of identities.
func TestRBACExact(t *testing.T) {
	nodeClaims := perms("resource.k8s.io/resourceclaims get,list,watch")
	relays := perms("core/pods create,get,list,watch,delete", "resource.k8s.io/resourceclaimtemplates create,get,list,watch",
		"core/configmaps get,list,watch", "core/configmaps update voip-relays-ledger",
		"dra.voip/relays list,watch", "dra.voip/relays/status update")
	want := map[string]map[string][]string{
		namespace + "/dra-voip-node": {
			"": perms("resource.k8s.io/resourceslices list,watch,create,update,delete", "core/nodes get,list,watch",
				"core/events create,patch", "dra.voip/endpointownerships get,list,watch", "dra.voip/endpointownerships/status update",
				"dra.voip/relayepochs create,get,list,watch,delete", "dra.voip/relayepochs/status update",
				"dra.voip/blockquarantines create,get,list", "dra.voip/holderreleases get,list", "dra.voip/holderreleases/status update",
				"dra.voip/addresspartitions get", "resource.k8s.io/resourceclaims list"),
			"relay-a": nodeClaims,
			"relay-b": nodeClaims,
		},
		namespace + "/voip-controller": {
			"": perms("dra.voip/endpointownerships get,list,watch", "dra.voip/endpointownerships/status update",
				"dra.voip/relayepochs get,list,watch,patch", "core/events create,patch", "dra.voip/controlterms get,update",
				"dra.voip/setauthorities get,list,watch,update", "dra.voip/relaydrains get,list,watch",
				"dra.voip/relaydrains/status update", "core/nodes get"),
			"relay-a": relays,
			"relay-b": relays,
			namespace: perms("coordination.k8s.io/leases create", "coordination.k8s.io/leases get,update voip-controller"),
		},
		"kamailio/voip-kamailio-executor": {
			"": perms("dra.voip/endpointownerships get,list,watch", "dra.voip/controlterms get", "dra.voip/setauthorities get,list",
				"dra.voip/relayepochs list", "dra.voip/endpointownerships/status update", "dra.voip/controlterms/status update",
				"dra.voip/setauthorities/status update", "dra.voip/relayepochs/status update", "core/events create"),
		},
	}
	var got map[string]map[string][]string
	for _, on := range []bool{false, true} {
		got = grants(t, mustRender(t, "--set", "managedNamespaces={relay-a,relay-b}", "--set", fmt.Sprintf("node.addressPartitions=%v", on)))
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("grants by namespace with node.addressPartitions=%v:\n got %q\nwant %q", on, got, want)
		}
	}
	// What dra-voip-node must never get, and what nobody gets.
	for id, scopes := range got {
		for ns, ps := range scopes {
			for _, p := range ps {
				node := id == namespace+"/dra-voip-node"
				if node && (strings.HasPrefix(p, "resource.k8s.io/resourceclaims/") || strings.HasPrefix(p, "core/pods ") ||
					strings.HasPrefix(p, "core/configmaps ")) || strings.Contains(p, "customresourcedefinitions") || strings.Contains(p, "*") {
					t.Errorf("%s may %s in %q", id, p, ns)
				}
			}
		}
	}
}

// TestAdminRole compares the administrator's roles with their uses in
// helmtest.AdminUses and checks that the chart binds them to no one.
func TestAdminRole(t *testing.T) {
	objs := mustRender(t, "--set", "managedNamespaces={relay-a}")
	var r rbacv1.ClusterRole
	get(t, objs, "ClusterRole", "dra-voip-admin", &r)
	var granted []string
	for _, rule := range r.Rules {
		if len(rule.NonResourceURLs) > 0 {
			t.Errorf("rule %+v grants URLs", rule)
		}
		granted = append(granted, expand(rule)...)
	}
	// enroll and reenroll read the Events about Nodes, which are in default.
	var events rbacv1.Role
	if ns := get(t, objs, "Role", "dra-voip-admin", &events); ns != "default" {
		t.Errorf("Role dra-voip-admin in %q, want default", ns)
	}
	var got []string
	for _, rule := range events.Rules {
		got = append(got, expand(rule)...)
	}
	if want := perms("core/events list"); !slices.Equal(got, want) {
		t.Errorf("Role dra-voip-admin grants %q, want %q", got, want)
	}
	granted = append(granted, got...)

	used := map[string]bool{}
	for _, u := range helmtest.AdminUses {
		kind, _, _ := strings.Cut(u.User, ":")
		if !slices.Contains([]string{"cli", "doc", "help"}, kind) {
			t.Errorf("%s: user %q", u.Perm, u.User)
		}
		used[u.Perm] = true
	}
	seen := map[string]bool{}
	for _, p := range granted {
		if seen[p] {
			t.Errorf("dra-voip-admin grants %s twice", p)
		}
		seen[p] = true
		if !used[p] {
			t.Errorf("dra-voip-admin grants %s, and nothing uses it", p)
		}
	}
	for _, p := range slices.Sorted(maps.Keys(used)) {
		if !seen[p] {
			t.Errorf("%s is used, and dra-voip-admin does not grant it", p)
		}
	}
	for _, o := range objs {
		if o.kind != "ClusterRoleBinding" && o.kind != "RoleBinding" {
			continue
		}
		var b rbacv1.RoleBinding
		decode(t, o, &b)
		if b.RoleRef.Name == "dra-voip-admin" {
			t.Errorf("%s %s binds dra-voip-admin", o.kind, o.name)
		}
	}
}

// TestAddressPartitionsArg checks that dra-voip-node has
// --address-partitions only with node.addressPartitions on, beside the
// flag of node.handover.
func TestAddressPartitionsArg(t *testing.T) {
	for _, on := range []bool{false, true} {
		var ds appsv1.DaemonSet
		get(t, mustRender(t, "--set", "node.handover=true", "--set", fmt.Sprintf("node.addressPartitions=%v", on)), "DaemonSet", "dra-voip-node", &ds)
		if args := ds.Spec.Template.Spec.Containers[0].Args; slices.Contains(args, "--address-partitions") != on ||
			!slices.Contains(args, "--handover-dir=/run/dra-voip-pod") {
			t.Errorf("node.addressPartitions=%v: args %q", on, args)
		}
	}
}
