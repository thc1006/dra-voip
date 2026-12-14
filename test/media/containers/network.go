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

package containers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

// Route is a static route of a network's containers: Dst through Via.
type Route struct {
	Dst netip.Prefix
	Via netip.Addr
}

// NetworkCreate creates an internal network, one with no route out but
// routes, which podman alone supports.
func (r *Runtime) NetworkCreate(ctx context.Context, name string, subnet netip.Prefix, labels map[string]string, routes ...Route) error {
	if err := checkName(name); err != nil {
		return err
	}
	if len(routes) > 0 && r.Name == "docker" {
		return fmt.Errorf("network %s: docker networks take no static route", name)
	}
	args := []string{"network", "create", "--internal", "--subnet", subnet.String()}
	for _, rt := range routes {
		args = append(args, "--route", rt.Dst.String()+","+rt.Via.String())
	}
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		args = append(args, "--label", k+"="+labels[k])
	}
	_, _, err := r.run(ctx, append(args, name)...)
	return err
}

// NetworkConnect attaches a running container to a network at ip.
func (r *Runtime) NetworkConnect(ctx context.Context, network, name string, ip netip.Addr) error {
	if err := errors.Join(checkName(network), checkName(name)); err != nil {
		return err
	}
	_, _, err := r.run(ctx, "network", "connect", "--ip", ip.String(), network, name)
	return err
}

// dockerNetworkID is what docker's bridge name is cut from.
var dockerNetworkID = regexp.MustCompile(`^[0-9a-f]{12}`)

// NetworkInterface returns the name of a network's bridge. Rootless podman
// creates it in its rootless network namespace when the first container
// joins. docker names it on the host after the network's ID.
func (r *Runtime) NetworkInterface(ctx context.Context, name string) (string, error) {
	if r.Name == "docker" {
		id, err := r.inspect(ctx, "network", name, "{{.Id}}")
		if err == nil && !dockerNetworkID.MatchString(id) {
			err = fmt.Errorf("network %s has ID %q, want 12 or more lowercase hex digits", name, id)
		}
		if err != nil {
			return "", err
		}
		br := "br-" + id[:12]
		// Rootless or remote docker keeps it where host commands do not reach.
		if _, err := r.InNetns(ctx, "ip", "-o", "link", "show", br); err != nil {
			return "", fmt.Errorf("bridge %s of network %s is not in this host's network namespace; is docker rootless or remote? %w", br, name, err)
		}
		return br, nil
	}
	br, err := r.inspect(ctx, "network", name, "{{.NetworkInterface}}")
	if err == nil && br == "" {
		err = fmt.Errorf("network %s has no bridge interface", name)
	}
	return br, err
}

// NetworkRemove removes a network.
func (r *Runtime) NetworkRemove(ctx context.Context, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	_, _, err := r.run(ctx, "network", "rm", name)
	return err
}

// NetworkExists reports whether a network exists.
func (r *Runtime) NetworkExists(ctx context.Context, name string) (bool, error) {
	if r.Name == "docker" {
		return r.listed(ctx, name, "network", "ls", "--filter", "name=^"+regexp.QuoteMeta(name)+"$", "--format", "{{.Name}}")
	}
	return r.exists(ctx, "network", "exists", name)
}

// NetworkLabel returns a network's label, or "" when it is unset.
func (r *Runtime) NetworkLabel(ctx context.Context, name, key string) (string, error) {
	return r.inspect(ctx, "network", name, `{{index .Labels "`+key+`"}}`)
}

// Owned lists the containers, running or not, and the networks that carry
// label, which is key=value.
func (r *Runtime) Owned(ctx context.Context, label string) (containers, networks []string, err error) {
	containers, err = r.names(ctx, "ps", "-a", "--filter", "label="+label, "--format", "{{.Names}}")
	if err != nil {
		return nil, nil, err
	}
	networks, err = r.names(ctx, "network", "ls", "--filter", "label="+label, "--format", "{{.Name}}")
	if err != nil {
		return nil, nil, err
	}
	return containers, networks, nil
}

// Running lists this user's running containers that carry label, which is
// key=value.
func (r *Runtime) Running(ctx context.Context, label string) ([]string, error) {
	return r.names(ctx, "ps", "--filter", "label="+label, "--format", "{{.Names}}")
}

// RunningCounts counts the running containers, whatever started them, and
// those whose every network is internal. podman only: docker's ps has no
// list of networks in JSON.
func (r *Runtime) RunningCounts(ctx context.Context) (running, internal int, err error) {
	out, _, err := r.run(ctx, "network", "ls", "--format", "json")
	var nets []struct {
		Name     string `json:"name"`
		Internal bool   `json:"internal"`
	}
	if err == nil {
		err = json.Unmarshal(out, &nets)
	}
	if err != nil {
		return 0, 0, err
	}
	in := map[string]bool{}
	for _, n := range nets {
		in[n.Name] = n.Internal
	}
	var ps []struct{ Networks []string }
	if out, _, err = r.run(ctx, "ps", "--format", "json"); err == nil {
		err = json.Unmarshal(out, &ps)
	}
	for _, c := range ps {
		if len(c.Networks) > 0 && !slices.ContainsFunc(c.Networks, func(n string) bool { return !in[n] }) {
			internal++
		}
	}
	return len(ps), internal, err
}

// NetnsSNMP returns /proc/net/snmp of the network namespace that holds the
// bridges of the runtime's networks.
func (r *Runtime) NetnsSNMP(ctx context.Context) ([]byte, error) {
	return r.InNetns(ctx, "cat", "/proc/net/snmp")
}

// InNetns runs a command where the bridges of the runtime's networks are:
// in rootless podman's network namespace, or on the host for docker. It
// returns the command's stdout.
func (r *Runtime) InNetns(ctx context.Context, args ...string) ([]byte, error) {
	if r.Name != "docker" {
		out, _, err := r.run(ctx, append([]string{"unshare", "--rootless-netns"}, args...)...)
		return out, err
	}
	if r.Host == nil {
		return nil, errors.New("no host command for docker")
	}
	out, _, err := r.Host(ctx, args...)
	if err != nil {
		err = fmt.Errorf("%s: %w", strings.Join(args, " "), err)
	}
	return out, err
}

// names returns the sorted output lines that start with Prefix; podman's
// filters alone are not trusted to keep other names out.
func (r *Runtime) names(ctx context.Context, args ...string) ([]string, error) {
	out, _, err := r.run(ctx, args...)
	if err != nil {
		return nil, err
	}
	var names []string
	for l := range strings.FieldsSeq(string(out)) {
		if strings.HasPrefix(l, Prefix) {
			names = append(names, l)
		}
	}
	slices.Sort(names)
	return names, nil
}
