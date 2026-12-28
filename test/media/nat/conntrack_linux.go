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

package nat

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"slices"

	"github.com/mdlayher/netlink"
	"golang.org/x/sys/unix"
)

// ctnetlink's messages and the attributes of a flow, which x/sys/unix
// lacks.
const (
	ctGet         = 1<<8 | 1 // subsystem ctnetlink, IPCTNL_MSG_CT_GET
	ctDelete      = 1<<8 | 2 // IPCTNL_MSG_CT_DELETE
	ctaTupleOrig  = 1
	ctaTupleReply = 2
	ctaTimeout    = 7
	ctaTupleIP    = 1
	ctaTupleProto = 2
	ctaIPv4Src    = 1
	ctaIPv4Dst    = 2
	ctaProtoNum   = 1
	ctaSrcPort    = 2
	ctaDstPort    = 3
)

// Flows returns the IPv4 UDP flows in the conntrack table of the network
// namespace ns, a file descriptor, or of the caller's if ns is 0. A copy of
// /proc/net/nf_conntrack can leave out some. It needs the module
// nf_conntrack_netlink, which the kernel loads for it if it can.
func Flows(ns int) ([]Mapping, error) {
	c, err := netlink.Dial(unix.NETLINK_NETFILTER, &netlink.Config{NetNS: ns})
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close() }()
	msgs, err := c.Execute(netlink.Message{
		Header: netlink.Header{Type: ctGet, Flags: netlink.Request | netlink.Dump},
		Data:   nfgenmsg,
	})
	if err != nil {
		return nil, fmt.Errorf("list the flows: %w", err)
	}
	var out []Mapping
	for _, msg := range msgs {
		m, proto, err := parseFlow(msg.Data[len(nfgenmsg):])
		if err != nil {
			return nil, fmt.Errorf("flow % x: %w", msg.Data, err)
		}
		if proto == unix.IPPROTO_UDP {
			out = append(out, m)
		}
	}
	return out, nil
}

// DeleteFlows deletes ms from the conntrack table of the network namespace
// ns, a file descriptor, or of the caller's if ns is 0. A flow that is gone
// already is no error. It needs the same module as Flows.
func DeleteFlows(ns int, ms []Mapping) error {
	c, err := netlink.Dial(unix.NETLINK_NETFILTER, &netlink.Config{NetNS: ns})
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	for _, m := range ms {
		b, err := flow(m)
		if err != nil {
			return err
		}
		_, err = c.Execute(netlink.Message{
			Header: netlink.Header{Type: ctDelete, Flags: netlink.Request | netlink.Acknowledge},
			Data:   slices.Concat(nfgenmsg, b),
		})
		if err != nil && !errors.Is(err, unix.ENOENT) {
			return fmt.Errorf("delete the flow of %v to %v: %w", m.Inner, m.Remote, err)
		}
	}
	return nil
}

// nfgenmsg is the struct before the attributes, for IPv4.
var nfgenmsg = []byte{unix.AF_INET, 0, 0, 0}

// parseFlow returns the flow with the attributes b and its protocol.
func parseFlow(b []byte) (m Mapping, proto uint8, err error) {
	ad, err := netlink.NewAttributeDecoder(b)
	if err != nil {
		return m, 0, err
	}
	ad.ByteOrder = binary.BigEndian
	var orig, reply tuple
	for ad.Next() {
		switch ad.Type() {
		case ctaTupleOrig:
			ad.Nested(orig.decode)
		case ctaTupleReply:
			ad.Nested(reply.decode)
		case ctaTimeout:
			m.Timeout = int(ad.Uint32())
		}
	}
	m.Inner = netip.AddrPortFrom(orig.src, orig.sport)
	m.Remote = netip.AddrPortFrom(orig.dst, orig.dport)
	m.Outer = netip.AddrPortFrom(reply.dst, reply.dport)
	return m, orig.proto, ad.Err()
}

type tuple struct {
	src, dst     netip.Addr
	sport, dport uint16
	proto        uint8
}

func (t *tuple) decode(ad *netlink.AttributeDecoder) error {
	for ad.Next() {
		switch ad.Type() {
		case ctaTupleIP:
			ad.Nested(func(ip *netlink.AttributeDecoder) error {
				for ip.Next() {
					switch ip.Type() {
					case ctaIPv4Src:
						t.src, _ = netip.AddrFromSlice(ip.Bytes())
					case ctaIPv4Dst:
						t.dst, _ = netip.AddrFromSlice(ip.Bytes())
					}
				}
				return nil
			})
		case ctaTupleProto:
			ad.Nested(func(p *netlink.AttributeDecoder) error {
				for p.Next() {
					switch p.Type() {
					case ctaProtoNum:
						t.proto = p.Uint8()
					case ctaSrcPort:
						t.sport = p.Uint16()
					case ctaDstPort:
						t.dport = p.Uint16()
					}
				}
				return nil
			})
		}
	}
	return nil
}

// flow encodes m's original tuple.
func flow(m Mapping) ([]byte, error) {
	ae := netlink.NewAttributeEncoder()
	ae.ByteOrder = binary.BigEndian
	ae.Nested(ctaTupleOrig, func(t *netlink.AttributeEncoder) error {
		t.Nested(ctaTupleIP, func(ip *netlink.AttributeEncoder) error {
			ip.Bytes(ctaIPv4Src, m.Inner.Addr().AsSlice())
			ip.Bytes(ctaIPv4Dst, m.Remote.Addr().AsSlice())
			return nil
		})
		t.Nested(ctaTupleProto, func(p *netlink.AttributeEncoder) error {
			p.Uint8(ctaProtoNum, unix.IPPROTO_UDP)
			p.Uint16(ctaSrcPort, m.Inner.Port())
			p.Uint16(ctaDstPort, m.Remote.Port())
			return nil
		})
		return nil
	})
	return ae.Encode()
}
