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

package containers_test

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/containers"
)

// seqRuntime answers the nth call with stdouts[n].
func seqRuntime(stdouts ...string) (*containers.Runtime, *[]string) {
	var calls []string
	return &containers.Runtime{Name: "podman", Cmd: func(_ context.Context, args ...string) ([]byte, []byte, error) {
		calls = append(calls, strings.Join(args, " "))
		return []byte(stdouts[len(calls)-1]), nil, nil
	}}, &calls
}

func TestNetwork(t *testing.T) {
	ctx := t.Context()
	rt, calls := seqRuntime("", "podman4\n", "", "", "r1\n")
	labels := map[string]string{"io.dravoip.tool": "g0run", "io.dravoip.run": "r1"}
	if err := rt.NetworkCreate(ctx, "dravoip-g0a", netip.MustParsePrefix("10.77.10.0/24"), labels); err != nil {
		t.Fatal(err)
	}
	if br, err := rt.NetworkInterface(ctx, "dravoip-g0a"); err != nil || br != "podman4" {
		t.Errorf("NetworkInterface = %q, %v", br, err)
	}
	if err := rt.NetworkRemove(ctx, "dravoip-g0a"); err != nil {
		t.Fatal(err)
	}
	if ok, err := rt.NetworkExists(ctx, "dravoip-g0a"); err != nil || !ok {
		t.Errorf("NetworkExists = %v, %v", ok, err)
	}
	if v, err := rt.NetworkLabel(ctx, "dravoip-g0a", "k"); err != nil || v != "r1" {
		t.Errorf("NetworkLabel = %q, %v", v, err)
	}
	want := []string{
		"network create --internal --subnet 10.77.10.0/24 --label io.dravoip.run=r1 --label io.dravoip.tool=g0run dravoip-g0a",
		"network inspect --format {{.NetworkInterface}} dravoip-g0a",
		"network rm dravoip-g0a",
		"network exists dravoip-g0a",
		`network inspect --format {{index .Labels "k"}} dravoip-g0a`,
	}
	if !slices.Equal(*calls, want) {
		t.Errorf("calls\n got %q\nwant %q", *calls, want)
	}
}

func TestNetworkRoutes(t *testing.T) {
	ctx := t.Context()
	rt, calls := seqRuntime("", "")
	route := containers.Route{Dst: netip.MustParsePrefix("10.77.10.0/24"), Via: netip.MustParseAddr("10.77.11.2")}
	if err := rt.NetworkCreate(ctx, "dravoip-g0a-nat", netip.MustParsePrefix("10.77.11.0/24"), nil, route); err != nil {
		t.Fatal(err)
	}
	if err := rt.NetworkConnect(ctx, "dravoip-g0a-nat", "dravoip-g0a-nat-router", netip.MustParseAddr("10.77.11.2")); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"network create --internal --subnet 10.77.11.0/24 --route 10.77.10.0/24,10.77.11.2 dravoip-g0a-nat",
		"network connect --ip 10.77.11.2 dravoip-g0a-nat dravoip-g0a-nat-router",
	}
	if !slices.Equal(*calls, want) {
		t.Errorf("calls\n got %q\nwant %q", *calls, want)
	}
	rt.Name = "docker"
	if err := rt.NetworkCreate(ctx, "dravoip-g0a-nat", netip.MustParsePrefix("10.77.11.0/24"), nil, route); err == nil ||
		!strings.Contains(err.Error(), "docker networks take no static route") {
		t.Errorf("docker: NetworkCreate with a route = %v, want an error", err)
	}
	for _, c := range [][2]string{{"podman", "dravoip-x"}, {"dravoip-g0a", "x"}} {
		if err := rt.NetworkConnect(ctx, c[0], c[1], netip.Addr{}); err == nil || !strings.Contains(err.Error(), "refusing to touch") {
			t.Errorf("NetworkConnect(%q, %q) = %v, want a refusal", c[0], c[1], err)
		}
	}
	if len(*calls) != 2 {
		t.Errorf("Cmd called: %q", (*calls)[2:])
	}
}

func TestNetworkInterfaceEmpty(t *testing.T) {
	rt, _ := seqRuntime("\n")
	if br, err := rt.NetworkInterface(t.Context(), "dravoip-g0a"); err == nil {
		t.Errorf("NetworkInterface = %q, want an error", br)
	}
}

func TestNetworkInterfaceDocker(t *testing.T) {
	// moby v28.5.2 libnetwork/drivers/bridge/bridge_linux.go L662 to L663.
	id := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n"
	rt, calls := seqRuntime(id, "0123456789a\n", "0123456789aBcdef\n", id)
	rt.Name = "docker"
	var host []string
	hostErr := error(nil)
	rt.Host = func(_ context.Context, args ...string) ([]byte, []byte, error) {
		host = append(host, strings.Join(args, " "))
		return nil, nil, hostErr
	}
	if br, err := rt.NetworkInterface(t.Context(), "dravoip-g0a"); err != nil || br != "br-0123456789ab" {
		t.Errorf("NetworkInterface = %q, %v; want br-0123456789ab", br, err)
	}
	if want := []string{"network inspect --format {{.Id}} dravoip-g0a"}; !slices.Equal(*calls, want) {
		t.Errorf("calls %q, want %q", *calls, want)
	}
	// The bridge must be where the host commands run.
	if want := []string{"ip -o link show br-0123456789ab"}; !slices.Equal(host, want) {
		t.Errorf("host calls %q, want %q", host, want)
	}
	for _, id := range []string{"short", "not hex"} {
		if br, err := rt.NetworkInterface(t.Context(), "dravoip-g0a"); err == nil {
			t.Errorf("%s ID: NetworkInterface = %q, want an error", id, br)
		}
	}
	hostErr = errors.New(`Device "br-0123456789ab" does not exist.`)
	if br, err := rt.NetworkInterface(t.Context(), "dravoip-g0a"); err == nil || !strings.Contains(err.Error(), "not in this host's network namespace") {
		t.Errorf("bridge elsewhere: NetworkInterface = %q, %v", br, err)
	}
}

func TestNetworkRefusesForeignName(t *testing.T) {
	rt, calls := seqRuntime()
	ctx := t.Context()
	if rt.NetworkCreate(ctx, "podman", netip.MustParsePrefix("10.0.0.0/24"), nil) == nil || rt.NetworkRemove(ctx, "podman") == nil {
		t.Error("foreign network name accepted")
	}
	if len(*calls) != 0 {
		t.Errorf("Cmd called: %q", *calls)
	}
}

func TestRunning(t *testing.T) {
	rt, calls := seqRuntime("dravoip-g0a-relay-1\ndravoip-b2-x\nx-dravoip-a\n")
	got, err := rt.Running(t.Context(), "io.dravoip.tool=g0run")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"dravoip-b2-x", "dravoip-g0a-relay-1"}; !slices.Equal(got, want) {
		t.Errorf("Running = %q, want %q", got, want)
	}
	if want := []string{"ps --filter label=io.dravoip.tool=g0run --format {{.Names}}"}; !slices.Equal(*calls, want) {
		t.Errorf("calls %q, want %q", *calls, want)
	}
}

func TestRunningCounts(t *testing.T) {
	nets := `[{"name":"podman","internal":false},{"name":"dravoip-g0a","internal":true},{"name":"kind","internal":false}]`
	ps := `[{"Names":["dravoip-g0a-relay-1"],"Networks":["dravoip-g0a"]},{"Names":["kind-control-plane"],"Networks":["kind"]},` +
		`{"Names":["both"],"Networks":["dravoip-g0a","podman"]},{"Names":["pasta"],"Networks":[]}]`
	rt, calls := seqRuntime(nets, ps)
	running, internal, err := rt.RunningCounts(t.Context())
	if err != nil || running != 4 || internal != 1 {
		t.Errorf("RunningCounts = %d, %d, %v; want 4, 1", running, internal, err)
	}
	if want := []string{"network ls --format json", "ps --format json"}; !slices.Equal(*calls, want) {
		t.Errorf("calls %q, want %q", *calls, want)
	}
	rt, _ = seqRuntime("[]", "not JSON")
	if _, _, err := rt.RunningCounts(t.Context()); err == nil {
		t.Error("RunningCounts of output that is not JSON did not fail")
	}
}

func TestOwned(t *testing.T) {
	rt, calls := seqRuntime("dravoip-g0a-ua-a\nx-dravoip-a\ndravoip-g0a-relay-1\n", "dravoip-g0a\n")
	cs, ns, err := rt.Owned(t.Context(), "io.dravoip.tool=g0run")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"dravoip-g0a-relay-1", "dravoip-g0a-ua-a"}; !slices.Equal(cs, want) {
		t.Errorf("containers %q, want %q", cs, want)
	}
	if want := []string{"dravoip-g0a"}; !slices.Equal(ns, want) {
		t.Errorf("networks %q, want %q", ns, want)
	}
	want := []string{
		"ps -a --filter label=io.dravoip.tool=g0run --format {{.Names}}",
		"network ls --filter label=io.dravoip.tool=g0run --format {{.Name}}",
	}
	if !slices.Equal(*calls, want) {
		t.Errorf("calls\n got %q\nwant %q", *calls, want)
	}
}

func TestNetnsSNMP(t *testing.T) {
	const snmp = "Ip: Forwarding ReasmReqds\nIp: 1 0\n"
	rt, calls := seqRuntime(snmp)
	if b, err := rt.NetnsSNMP(t.Context()); err != nil || string(b) != snmp {
		t.Errorf("NetnsSNMP = %q, %v; want %q", b, err, snmp)
	}
	if want := []string{"unshare --rootless-netns cat /proc/net/snmp"}; !slices.Equal(*calls, want) {
		t.Errorf("calls %q, want %q", *calls, want)
	}

	// docker's bridges are in the host's namespace.
	rt, calls = seqRuntime()
	rt.Name = "docker"
	var host []string
	rt.Host = func(_ context.Context, args ...string) ([]byte, []byte, error) {
		host = args
		return []byte(snmp), nil, nil
	}
	if b, err := rt.NetnsSNMP(t.Context()); err != nil || string(b) != snmp ||
		strings.Join(host, " ") != "cat /proc/net/snmp" || len(*calls) > 0 {
		t.Errorf("docker NetnsSNMP = %q, %v; host argv %q, runtime calls %q", b, err, host, *calls)
	}
}

func TestInNetns(t *testing.T) {
	rt, calls := seqRuntime("5: podman4: <UP>\n")
	if b, err := rt.InNetns(t.Context(), "ip", "-o", "link", "show", "podman4"); err != nil || string(b) != "5: podman4: <UP>\n" {
		t.Errorf("InNetns = %q, %v", b, err)
	}
	if want := []string{"unshare --rootless-netns ip -o link show podman4"}; !slices.Equal(*calls, want) {
		t.Errorf("calls %q, want %q", *calls, want)
	}

	// docker's bridges are in the host's namespace.
	rt, calls = seqRuntime("")
	rt.Name = "docker"
	var host []string
	rt.Host = func(_ context.Context, args ...string) ([]byte, []byte, error) {
		host = args
		return []byte("7: br-1: <UP>\n"), nil, nil
	}
	if b, err := rt.InNetns(t.Context(), "ip", "-o", "link", "show", "br-1"); err != nil || string(b) != "7: br-1: <UP>\n" ||
		strings.Join(host, " ") != "ip -o link show br-1" || len(*calls) > 0 {
		t.Errorf("docker InNetns = %q, %v; host argv %q, runtime calls %q", b, err, host, *calls)
	}
	rt.Host = nil
	if _, err := rt.InNetns(t.Context(), "ip"); err == nil {
		t.Error("docker InNetns without a host command did not fail")
	}
}
