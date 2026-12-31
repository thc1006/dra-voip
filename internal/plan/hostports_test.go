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

package plan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

func TestNodePortRange(t *testing.T) {
	for _, tc := range []struct {
		args []string // each Pod's flag, "" for none
		want string
	}{
		{nil, "no kube-apiserver Pod"},
		{[]string{""}, "{30000 32767}"},
		{[]string{"--service-node-port-range=31000-31999"}, "{31000 31999}"},
		{[]string{"--service-node-port-range=31000+100"}, "{31000 31099}"},
		{[]string{"--service-node-port-range=31999-31000"}, `bad port range "31999-31000"`},
		{[]string{"--service-node-port-range=31000-31999", ""}, "disagree"},
	} {
		kc := fake.NewClientset()
		for i, a := range tc.args {
			if _, err := kc.CoreV1().Pods("kube-system").Create(t.Context(), apiserver(fmt.Sprint("kube-apiserver-", i), a), metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		got, err := nodePortRange(t.Context(), kc)
		s := fmt.Sprint(err)
		if err == nil {
			s = fmt.Sprint(*got)
		}
		if !strings.Contains(s, tc.want) {
			t.Errorf("%q: %s, want %s", tc.args, s, tc.want)
		}
	}
}

func TestParsePorts(t *testing.T) {
	want := Ports{sockdiag.TCP, netip.MustParseAddr("127.0.0.1"), 26001, 26002}
	if p, err := ParsePorts(want.String()); p != want || err != nil {
		t.Errorf("%v parsed as %v, %v", want, p, err)
	}
	for _, bad := range []string{"", "sctp/127.0.0.1:1-2", "tcp/127.0.0.1", "tcp/127.0.0.1:2-1", "tcp/localhost:1-2", "udp/127.0.0.1:1"} {
		if p, err := ParsePorts(bad); err == nil {
			t.Errorf("%q parsed as %v", bad, p)
		}
	}
}

func TestHostSysctls(t *testing.T) {
	f := HostFacts{PortRange: "32768\t60999", ReservedPorts: "9440,30000-30010", UnprivilegedPortStart: "1024"}
	nf, err := nodeFacts(f)
	if err != nil || fmt.Sprint(nf.Ephemeral, nf.Reserved, nf.UnprivilegedPortStart) != "{32768 60999} [{9440 9440} {30000 30010}] 1024" {
		t.Errorf("%+v, %v", nf, err)
	}
	for _, bad := range []HostFacts{
		{PortRange: "32768", UnprivilegedPortStart: "1024"},
		{PortRange: "1 2", ReservedPorts: "9440-", UnprivilegedPortStart: "1024"},
		{PortRange: "1 2", UnprivilegedPortStart: "65536"},
	} {
		if _, err := nodeFacts(bad); err == nil {
			t.Errorf("%+v parsed", bad)
		}
	}
}

// record is lab.IP with one block, owned by node.
func record(node, ip string) v1alpha1.EndpointOwnership {
	l := func(tr, bind string, port int32) v1alpha1.ListenerSpec {
		return v1alpha1.ListenerSpec{Transport: tr, BindIP: bind, Port: port}
	}
	return v1alpha1.EndpointOwnership{ObjectMeta: metav1.ObjectMeta{Name: "lab." + ip}, Spec: v1alpha1.EndpointOwnershipSpec{
		Realm: "lab", LocalIP: ip, IPFamily: "IPv4", Owners: []v1alpha1.Owner{{NodeName: "x"}, {NodeName: node}},
		Blocks: []v1alpha1.BlockEntry{{Name: "ep-" + ip, AdvertisedIP: ip, MediaFirst: 20000, MediaLast: 20255,
			GateIngress: l("UDP", ip, 25001), RelayBackend: l("TCP", "127.0.0.1", 26001), KamailioSetID: 1, Authority: "dra"}}}}
}

func socket(p sockdiag.Proto, addr string, ino uint64) sockdiag.Socket {
	return sockdiag.Socket{Proto: p, Local: netip.MustParseAddrPort(addr), Inode: ino}
}

func TestPreflightHostPorts(t *testing.T) {
	good := goodHost
	good.Addresses = []netip.Addr{netip.MustParseAddr("10.77.0.11")}
	good.TCP.Sockets = []sockdiag.Socket{socket(sockdiag.TCP, "127.0.0.1:9440", 7), socket(sockdiag.TCP, "127.0.0.1:26001", 9)}
	good.UDP.Sockets = []sockdiag.Socket{socket(sockdiag.UDP, "10.77.0.11:25001", 8), socket(sockdiag.UDP, "10.77.0.11:20256", 10)}
	good.Owners = map[uint64]Process{7: {"dra-voip-node", "containerd-shim"}, 8: {"voip-relay", "containerd-shim"},
		9: {"rtpengine", "voip-relay"}, 10: {"rtpengine", ""}}
	bad := goodHost
	bad.PortRange, bad.ReservedPorts, bad.UnprivilegedPortStart = "9000 20000", "26001", "25002"
	bad.TCP.Sockets = []sockdiag.Socket{socket(sockdiag.TCP, "0.0.0.0:9440", 7)}
	bad.UDP.Sockets = []sockdiag.Socket{socket(sockdiag.UDP, "[::]:20255", 8), socket(sockdiag.UDP, "10.77.0.12:25001", 9)}
	bad.TCP.Sockets = append(bad.TCP.Sockets, socket(sockdiag.TCP, "127.0.0.1:26001", 10))
	// 8 is an rtpengine left from G0b; 10 holds the backend but is no relay.
	bad.Owners = map[uint64]Process{7: {"nginx", "systemd"}, 8: {"rtpengine", "containerd-shim"}, 10: {"voip-relay", "containerd-shim"}}
	odd := goodHost
	odd.TCP.Complete = false
	kc := fake.NewClientset(node("a", nil), node("b", nil), node("c", nil), apiserver("kube-apiserver-a"))
	rs := fakeRecords{items: []v1alpha1.EndpointOwnership{record("a", "10.77.0.11"), record("b", "10.77.0.12")}}
	ex := fakeNodes(t, nil, map[string]any{"a": good, "b": bad, "c": odd})
	args := map[string][]string{}
	r, err := Preflight(t.Context(), kc, rs, func(ctx context.Context, n string, stdin io.Reader, argv ...string) ([]byte, error) {
		args[n] = argv[5:]
		return ex(ctx, n, stdin, argv...)
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(args) != "map[a:[-counters media-ep-10.77.0.11 "+
		"-ports udp/10.77.0.11:20000-20255,udp/10.77.0.11:25001-25001,tcp/127.0.0.1:26001-26001] "+
		"b:[-counters media-ep-10.77.0.12 "+
		"-ports udp/10.77.0.12:20000-20255,udp/10.77.0.12:25001-25001,tcp/127.0.0.1:26001-26001] c:[]]" {
		t.Errorf("node-facts arguments %q", args)
	}
	want := []string{
		"ok   node-port-range cluster",
		"ok   host-ports a", "ok   readyz-port a", "ok   block-sockets a",
		"FAIL host-ports b: hostRange: b with dra-voip-node /readyz TCP 127.0.0.1:9440 in ip_local_port_range 9000-20000; " +
			"localIPAbsent: localIP: ep-10.77.0.12 with node addresses; " +
			"hostRange: media: ep-10.77.0.12 with ip_local_port_range 9000-20000; " +
			"hostRange: media: ep-10.77.0.12 with ip_unprivileged_port_start 25002; " +
			"hostRange: gateIngress: ep-10.77.0.12 with ip_unprivileged_port_start 25002; " +
			"hostRange: relayBackend: ep-10.77.0.12 with ip_local_reserved_ports 26001-26001",
		`FAIL readyz-port b: 0.0.0.0:9440 is held by "nginx" under "systemd"`,
		`FAIL block-sockets b: [::]:20255 is held by "rtpengine" under "containerd-shim"; ` +
			`10.77.0.12:25001 is held by "" under ""; 127.0.0.1:26001 is held by "voip-relay" under "containerd-shim"`,
		"warn host-ports c: no block checked: no record has one for the node, and no inventory names the node",
		"FAIL readyz-port c: incomplete socket dump for 127.0.0.1 9440-9440",
		"warn block-sockets c: no block checked: no record has one for the node, and no inventory names the node",
	}
	if got := only(lines(t, r), "node-port-range", "host-ports", "readyz-port", "block-sockets"); !slices.Equal(got, want) {
		t.Errorf("report:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Before a block is recorded the inventory's blocks are checked, but not one
// that is retired there or recorded, here retired. Without an inventory
// there is a warning for each item that checks blocks, and no pass.
func TestPreflightPlannedBlocks(t *testing.T) {
	kc := fake.NewClientset(node("worker-a", nil), node("worker-b", nil), apiserver("kube-apiserver-a"))
	inv, err := Load(labFile(t, func(_, b0 map[string]any) { b0["retired"] = true }))
	if err != nil {
		t.Fatal(err)
	}
	l, err := inv.layout()
	if err != nil {
		t.Fatal(err)
	}
	retired := record("worker-a", "10.77.0.11")
	retired.Spec.Blocks[0].Name, retired.Spec.Blocks[0].Retired = l.blocks[1].Name, true
	want := map[string][]string{}
	for i, b := range l.blocks {
		if i > 1 {
			want[b.Node] = append(want[b.Node], "media-"+b.Name)
		}
	}
	const no = "no block checked: no record has one for the node, and no inventory names the node"
	for name, check := range map[string]func(context.Context, kubernetes.Interface, Records, Exec, []byte, *Inventory) (Report, error){
		"preflight": Preflight, "postinstall-check": PostinstallCheck} {
		counters, ports := map[string][]string{}, map[string]int{}
		ex := func(_ context.Context, n string, _ io.Reader, argv ...string) ([]byte, error) {
			for i, a := range argv {
				switch a {
				case "-counters":
					counters[n] = strings.Split(argv[i+1], ",")
				case "-ports":
					ports[n] = len(strings.Split(argv[i+1], ","))
				}
			}
			return json.Marshal(goodHost)
		}
		if _, err := check(t.Context(), kc, fakeRecords{items: []v1alpha1.EndpointOwnership{retired}}, ex, nil, inv); err != nil {
			t.Fatal(err)
		}
		for n, cs := range want {
			if !slices.Equal(counters[n], cs) || ports[n] != 3*len(cs) {
				t.Errorf("%s on %s: counters %q and %d ports, want %q and %d", name, n, counters[n], ports[n], cs, 3*len(cs))
			}
		}
		r, err := check(t.Context(), kc, fakeRecords{}, ex, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		warned := []string{"warn host-ports worker-a: " + no, "warn block-sockets worker-a: " + no, "warn nft worker-a: " + no}
		got := slices.DeleteFunc(only(lines(t, r), "host-ports", "block-sockets", "nft"), func(s string) bool { return !strings.Contains(s, "worker-a") })
		if !slices.Equal(got, warned) {
			t.Errorf("%s without blocks: %q, want %q", name, got, warned)
		}
	}
}

func TestPreflightRecords(t *testing.T) {
	kc := fake.NewClientset(node("a", nil), apiserver("kube-apiserver-a"))
	ex := fakeNodes(t, nil, map[string]any{"a": goodHost})
	noCRD := apierrors.NewNotFound(schema.GroupResource{Group: "dra.voip", Resource: "endpointownerships"}, "")
	if r, err := Preflight(t.Context(), kc, fakeRecords{err: noCRD}, ex, nil, nil); err != nil || !r[:len(r)-1].OK() {
		t.Errorf("before the CRDs: %v, %v", r, err)
	}
	if _, err := Preflight(t.Context(), kc, fakeRecords{err: errors.New("boom")}, ex, nil, nil); err == nil {
		t.Error("list error ignored")
	}
	bad := record("a", "10.77.0.11")
	bad.Spec.Blocks[0].MediaLast = 20001
	if _, err := Preflight(t.Context(), kc, fakeRecords{items: []v1alpha1.EndpointOwnership{bad}}, ex, nil, nil); err == nil ||
		!strings.Contains(err.Error(), "lab.10.77.0.11 block ep-10.77.0.11") {
		t.Errorf("bad block: %v", err)
	}
	retired := bad.DeepCopy()
	retired.Spec.Retired = true
	bad.Spec.Blocks[0].Retired = true
	if _, err := Preflight(t.Context(), kc, fakeRecords{items: []v1alpha1.EndpointOwnership{bad, *retired}}, ex, nil, nil); err != nil {
		t.Errorf("retired: %v", err)
	}
}
