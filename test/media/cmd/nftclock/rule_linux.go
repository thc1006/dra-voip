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

package main

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
	"github.com/google/nftables/userdata"
	"golang.org/x/sys/unix"
)

// labTable is the lab's bridge table. labChains are its chains pre and
// post, the only ones -netlink loads into, and ifaceOf the interface a
// rule in each starts with.
var (
	labTable  = &nftables.Table{Name: "dravoip_lab", Family: nftables.TableFamilyBridge}
	labChains = []*nftables.Chain{{Name: "pre", Table: labTable}, {Name: "post", Table: labTable}}
	ifaceOf   = map[string]string{"pre": "iifname", "post": "oifname"}
)

var (
	ifname  = regexp.MustCompile(`^"([a-z0-9-]{1,15})"$`)
	comment = regexp.MustCompile(`^"(dravoip:[a-z0-9-]+)"$`)
)

// parseRule returns the rule that cmd loads into one of labChains, with
// the expressions nft 1.1.3 sends for it, or an error for any other
// command. cmd is add rule, or replace rule by handle, with iifname in pre
// or oifname in post, then ip saddr or daddr and udp sport or dport
// matches, then optionally, after a udp match, the start of the UDP
// payload, then optionally numgen inc mod 2 == 0, then counter,
// optionally drop, and comment.
func parseRule(cmd string) (*nftables.Rule, error) {
	f := strings.Fields(cmd)
	r := &nftables.Rule{Table: labTable}
	if len(f) > 4 && strings.Join(f[1:4], " ") == "rule bridge dravoip_lab" {
		if i := slices.IndexFunc(labChains, func(c *nftables.Chain) bool { return c.Name == f[4] }); i >= 0 {
			r.Chain = labChains[i]
		}
	}
	switch {
	case r.Chain != nil && len(f) > 5 && f[0] == "add":
		f = f[5:]
	case r.Chain != nil && len(f) > 7 && f[0] == "replace" && f[5] == "handle":
		h, err := strconv.ParseUint(f[6], 10, 64)
		if err != nil || h == 0 {
			return nil, fmt.Errorf("bad handle %q", f[6])
		}
		r.Handle, f = h, f[7:]
	default:
		return nil, fmt.Errorf("not add or replace rule in bridge dravoip_lab pre or post: %q", cmd)
	}
	if len(f) < 4 || f[0] != ifaceOf[r.Chain.Name] || !ifname.MatchString(f[1]) {
		return nil, fmt.Errorf("does not start with %s and an interface: %q", ifaceOf[r.Chain.Name], cmd)
	}
	key := expr.MetaKeyIIFNAME
	if f[0] == "oifname" {
		key = expr.MetaKeyOIFNAME
	}
	name := make([]byte, unix.IFNAMSIZ)
	copy(name, ifname.FindStringSubmatch(f[1])[1])
	r.Exprs = []expr.Any{&expr.Meta{Key: key, Register: 1}, eq(name)}
	ip, udp := false, false
	f = f[2:]
	for len(f) >= 3 && (f[0] == "ip" || f[0] == "udp") {
		var e []expr.Any
		var err error
		if f[0] == "ip" {
			e, err = ipMatch(f[1], f[2], !ip)
			ip = true
		} else {
			e, err = udpMatch(f[1], f[2], !udp)
			udp = true
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %q", err, cmd)
		}
		r.Exprs, f = append(r.Exprs, e...), f[3:]
	}
	if len(f) >= 2 && udp && strings.HasPrefix(f[0], "@th,") {
		e, err := payloadMatch(f[0], f[1])
		if err != nil {
			return nil, fmt.Errorf("%w: %q", err, cmd)
		}
		r.Exprs, f = append(r.Exprs, e...), f[2:]
	}
	if len(f) >= 6 && strings.Join(f[:6], " ") == "numgen inc mod 2 == 0" {
		r.Exprs = append(r.Exprs, &expr.Numgen{Register: 1, Modulus: 2, Type: unix.NFT_NG_INCREMENTAL}, eq(make([]byte, 4)))
		f = f[6:]
	}
	r.Exprs = append(r.Exprs, &expr.Counter{})
	tail := strings.Join(f, " ")
	c, ok := strings.CutPrefix(tail, "counter drop comment ")
	if ok {
		r.Exprs = append(r.Exprs, &expr.Verdict{Kind: expr.VerdictDrop})
	} else {
		c, ok = strings.CutPrefix(tail, "counter comment ")
	}
	m := comment.FindStringSubmatch(c)
	if !ok || m == nil {
		return nil, fmt.Errorf("does not end in counter, drop if any, and a dravoip comment: %q", cmd)
	}
	r.UserData = userdata.AppendString(nil, userdata.TypeComment, m[1])
	return r, nil
}

// ipMatch matches ip saddr or daddr a, after nft's check of the EtherType
// for the first ip match of a rule.
func ipMatch(field, a string, first bool) ([]expr.Any, error) {
	offset := map[string]uint32{"saddr": 12, "daddr": 16}[field]
	addr, err := netip.ParseAddr(a)
	if offset == 0 || err != nil || !addr.Is4() {
		return nil, fmt.Errorf("bad ip match %s %s", field, a)
	}
	var e []expr.Any
	if first {
		e = []expr.Any{&expr.Meta{Key: expr.MetaKeyPROTOCOL, Register: 1}, eq(binary.BigEndian.AppendUint16(nil, unix.ETH_P_IP))}
	}
	b := addr.As4()
	return append(e, &expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: offset, Len: 4}, eq(b[:])), nil
}

// udpMatch matches udp sport or dport p, a port or a range lo-hi, after
// nft's check of the layer 4 protocol for the first udp match of a rule.
func udpMatch(field, p string, first bool) ([]expr.Any, error) {
	offset, ok := map[string]uint32{"sport": 0, "dport": 2}[field]
	lo, hi, isRange := strings.Cut(p, "-")
	if !isRange {
		hi = lo
	}
	l, err1 := port(lo)
	h, err2 := port(hi)
	if !ok || err1 != nil || err2 != nil || l > h {
		return nil, fmt.Errorf("bad udp match %s %s", field, p)
	}
	var e []expr.Any
	if first {
		e = []expr.Any{&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1}, eq([]byte{unix.IPPROTO_UDP})}
	}
	e = append(e, &expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: offset, Len: 2})
	if l == h {
		return append(e, eq(binary.BigEndian.AppendUint16(nil, l))), nil
	}
	return append(e, &expr.Range{Op: expr.CmpOpEq, Register: 1,
		FromData: binary.BigEndian.AppendUint16(nil, l), ToData: binary.BigEndian.AppendUint16(nil, h)}), nil
}

// payloadMatch matches @th,64,<bits> 0x<hex>, the first 1 to 16 bytes
// of the UDP payload.
func payloadMatch(at, v string) ([]expr.Any, error) {
	bits, ok := strings.CutPrefix(at, "@th,64,")
	n, err := strconv.Atoi(bits)
	b, herr := hex.DecodeString(strings.TrimPrefix(v, "0x"))
	if !ok || err != nil || herr != nil || !strings.HasPrefix(v, "0x") || n < 8 || n > 128 || n%8 != 0 || len(b) != n/8 {
		return nil, fmt.Errorf("bad payload match %s %s", at, v)
	}
	return []expr.Any{&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 8, Len: uint32(n / 8)}, eq(b)}, nil
}

func port(s string) (uint16, error) {
	p, err := strconv.ParseUint(s, 10, 16)
	if err == nil && p == 0 {
		err = fmt.Errorf("bad port %q", s)
	}
	return uint16(p), err
}

func eq(data []byte) *expr.Cmp {
	return &expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: data}
}
