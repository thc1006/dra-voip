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
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// Records lists EndpointOwnerships; *kube.EO is one.
type Records interface {
	List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.EndpointOwnershipList, error)
}

type namedBlock struct {
	name  string
	block endpoint.Block
}

// readyzIP is the address of dra-voip-node's readyz listener.
var readyzIP = netip.AddrFrom4([4]byte{127, 0, 0, 1})

// Ports is a port range on which node-facts reads the sockets that a
// listener on Bind collides with.
type Ports struct {
	Proto       sockdiag.Proto
	Bind        netip.Addr
	First, Last uint16
}

// String is what ParsePorts reads: udp/10.77.0.11:20000-20255.
func (p Ports) String() string {
	proto := "udp"
	if p.Proto == sockdiag.TCP {
		proto = "tcp"
	}
	return fmt.Sprintf("%s/%v:%d-%d", proto, p.Bind, p.First, p.Last)
}

// ParsePorts parses a String of Ports.
func ParsePorts(s string) (Ports, error) {
	proto, rest, _ := strings.Cut(s, "/")
	bind, ports, _ := strings.Cut(rest, ":")
	p := Ports{Proto: map[string]sockdiag.Proto{"udp": sockdiag.UDP, "tcp": sockdiag.TCP}[proto]}
	r, err := endpoint.ParsePortRange(ports)
	if err == nil {
		p.Bind, err = netip.ParseAddr(bind)
	}
	p.First, p.Last = r.First, r.Last
	if err != nil || p.String() != s {
		return Ports{}, fmt.Errorf("bad ports %q", s)
	}
	return p, nil
}

// blockPorts are the port ranges of a block's listeners.
func blockPorts(b endpoint.Block) []Ports {
	return []Ports{
		{sockdiag.UDP, b.LocalIP, b.MediaFirst, b.MediaLast},
		{sockdiag.UDP, b.GateIngress.BindIP, b.GateIngress.Port, b.GateIngress.Port},
		{sockdiag.TCP, b.RelayBackend.BindIP, b.RelayBackend.Port, b.RelayBackend.Port},
	}
}

// nodeBlocks returns the blocks that are not retired by the node of their
// record's last owner, and those of planned that no record has by the
// inventory's node. Before the CRDs are installed there is no record.
func nodeBlocks(ctx context.Context, rs Records, planned []endpoint.Placed) (map[string][]namedBlock, error) {
	l, err := rs.List(ctx, metav1.ListOptions{})
	if apierrors.IsNotFound(err) {
		l = &v1alpha1.EndpointOwnershipList{}
	} else if err != nil {
		return nil, err
	}
	m := map[string][]namedBlock{}
	recorded := map[string]bool{}
	for _, eo := range l.Items {
		s := eo.Spec
		for _, e := range s.Blocks {
			recorded[e.Name] = true
		}
		if s.Retired || len(s.Owners) == 0 {
			continue
		}
		node := s.Owners[len(s.Owners)-1].NodeName
		for _, e := range s.Blocks {
			if e.Retired {
				continue
			}
			b, err := endpoint.ParseBlock(endpoint.RawBlock{Realm: s.Realm, LocalIP: s.LocalIP, AdvertisedIP: e.AdvertisedIP,
				MediaFirst: e.MediaFirst, MediaLast: e.MediaLast, GateIngress: raw(e.GateIngress), RelayBackend: raw(e.RelayBackend),
				KamailioSetID: int64(e.KamailioSetID), Authority: e.Authority})
			if err != nil {
				return nil, fmt.Errorf("%s block %s: %w", eo.Name, e.Name, err)
			}
			m[node] = append(m[node], namedBlock{e.Name, b})
		}
	}
	for _, p := range planned {
		if !p.Retired && !recorded[p.Name] {
			m[p.Node] = append(m[p.Node], namedBlock{p.Name, p.Block})
		}
	}
	return m, nil
}

func raw(l v1alpha1.ListenerSpec) endpoint.RawListener {
	return endpoint.RawListener{Transport: l.Transport, BindIP: l.BindIP, Port: int64(l.Port)}
}

// nodePortRange reads --service-node-port-range off the kube-apiserver
// Pods; without the flag the range is kube-apiserver's default.
func nodePortRange(ctx context.Context, kc kubernetes.Interface) (*endpoint.PortRange, error) {
	pods, err := kc.CoreV1().Pods("kube-system").List(ctx, metav1.ListOptions{LabelSelector: "component=kube-apiserver"})
	if err != nil {
		return nil, err
	}
	if len(pods.Items) == 0 {
		return nil, errors.New("no kube-apiserver Pod in kube-system")
	}
	var got *endpoint.PortRange
	for _, p := range pods.Items {
		r := endpoint.DefaultNodePortRange
		for _, c := range p.Spec.Containers {
			vs := flagValues(slices.Concat(c.Command, c.Args), "--service-node-port-range")
			if len(vs) == 0 {
				continue
			}
			// kube-apiserver takes the last one.
			if r, err = endpoint.ParsePortRange(vs[len(vs)-1]); err != nil {
				return nil, fmt.Errorf("%s: --service-node-port-range: %w", p.Name, err)
			}
		}
		if got != nil && *got != r {
			return nil, fmt.Errorf("kube-apiserver Pods disagree on --service-node-port-range: %v and %v", *got, r)
		}
		got = &r
	}
	return got, nil
}

// flagValues returns the values of flag in args, as --flag=value or as two
// arguments. As in kube-apiserver, a _ in a flag's name stands for a -.
func flagValues(args []string, flag string) []string {
	var vs []string
	for i, a := range args {
		name, v, ok := strings.Cut(a, "=")
		if strings.ReplaceAll(name, "_", "-") != flag {
			continue
		}
		if ok {
			vs = append(vs, v)
		} else if i+1 < len(args) {
			vs = append(vs, args[i+1])
		}
	}
	return vs
}

// checkPorts checks the node's host ranges against its own listeners and
// its blocks, and who holds TCP 127.0.0.1:9440 and the blocks' ports:
// dra-voip-node, voip-relay on the gate, and on media and the backend the
// rtpengine a voip-relay started, unlike one left from G0b. Once dra-voip
// is installed, dra-voip-node must hold 9440.
func checkPorts(r *Report, node string, f HostFacts, nodePort *endpoint.PortRange, blocks []namedBlock, installed bool) {
	nf, err := endpoint.ParsePortSysctls(f.PortRange, f.ReservedPorts, f.UnprivilegedPortStart)
	if err == nil {
		nf.Addresses, nf.NodePort = f.Addresses, nodePort
		var errs []error
		cs := endpoint.NodeCollisions(node, nf)
		for _, b := range blocks {
			cs = append(cs, endpoint.HostCollisions(b.name, b.block, nf)...)
		}
		for _, c := range cs {
			errs = append(errs, errors.New(c.String()))
		}
		err = errors.Join(errs...)
	}
	r.add("host-ports", node, err)
	err = held(f, f.TCP, readyzIP, sockdiag.TCP, endpoint.NodeReadyzPort, endpoint.NodeReadyzPort, Process{Comm: "dra-voip-node"})
	if s := sockdiag.Occupied(f.TCP, readyzIP, sockdiag.TCP, endpoint.NodeReadyzPort, endpoint.NodeReadyzPort); err == nil && installed && len(s.Live) == 0 {
		err = errors.New("dra-voip-node does not listen on TCP 127.0.0.1:9440")
	}
	r.add("readyz-port", node, err)
	relay := Process{Comm: "voip-relay"}
	rtpengine := Process{Comm: "rtpengine", Parent: "voip-relay"}
	var errs []error
	for _, b := range blocks {
		k := b.block
		errs = append(errs, held(f, f.UDP, k.LocalIP, sockdiag.UDP, k.MediaFirst, k.MediaLast, rtpengine))
		errs = append(errs, held(f, f.UDP, k.GateIngress.BindIP, sockdiag.UDP, k.GateIngress.Port, k.GateIngress.Port, relay))
		errs = append(errs, held(f, f.TCP, k.RelayBackend.BindIP, sockdiag.TCP, k.RelayBackend.Port, k.RelayBackend.Port, rtpengine))
	}
	r.add("block-sockets", node, errors.Join(errs...))
}

// held fails for a live socket in the range that a process other than
// ours holds, and for an incomplete dump. ours without a parent takes any.
func held(f HostFacts, d sockdiag.Dump, bind netip.Addr, p sockdiag.Proto, first, last uint16, ours Process) error {
	s := sockdiag.Occupied(d, bind, p, first, last)
	if !s.Complete {
		return fmt.Errorf("incomplete socket dump for %v %d-%d", bind, first, last)
	}
	var errs []error
	for _, k := range s.Live {
		if o := f.Owners[k.Inode]; o.Comm != ours.Comm || ours.Parent != "" && o.Parent != ours.Parent {
			errs = append(errs, fmt.Errorf("%v is held by %q under %q", k.Local, o.Comm, o.Parent))
		}
	}
	return errors.Join(errs...)
}
