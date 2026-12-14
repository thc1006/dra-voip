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
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/google/nftables/expr"
)

// TestParseRuleAsNFT compares each rule with what nft 1.1.3 sent for the
// same command, as nft --debug=netlink listed it in a throwaway netns.
func TestParseRuleAsNFT(t *testing.T) {
	b, err := os.ReadFile("testdata/nft-1.1.3.txt")
	if err != nil {
		t.Fatal(err)
	}
	for c := range strings.SplitSeq(string(b), "\n\n") {
		cmd, want, _ := strings.Cut(strings.TrimSpace(c), "\n")
		r, err := parseRule(cmd)
		if err != nil {
			t.Errorf("parseRule(%q): %v", cmd, err)
			continue
		}
		var got []string
		for _, e := range r.Exprs {
			got = append(got, debugLine(e))
		}
		got = append(got, fmt.Sprintf("userdata = { %s }", printable(r.UserData)))
		if g := strings.Join(got, "\n"); g != want || r.Handle != 0 || r.Chain.Name != strings.Fields(cmd)[4] {
			t.Errorf("parseRule(%q) gives handle %d in chain %s and\n%s\nwant handle 0 and\n%s", cmd, r.Handle, r.Chain.Name, g, want)
		}
	}
}

// debugLine prints e as libnftnl does for nft --debug=netlink.
func debugLine(e expr.Any) string {
	switch e := e.(type) {
	case *expr.Meta:
		key := map[expr.MetaKey]string{expr.MetaKeyIIFNAME: "iifname", expr.MetaKeyOIFNAME: "oifname", expr.MetaKeyPROTOCOL: "protocol", expr.MetaKeyL4PROTO: "l4proto"}[e.Key]
		return fmt.Sprintf("[ meta load %s => reg %d ]", key, e.Register)
	case *expr.Cmp:
		return fmt.Sprintf("[ cmp eq reg %d %s ]", e.Register, words(e.Data))
	case *expr.Payload:
		base := map[expr.PayloadBase]string{expr.PayloadBaseNetworkHeader: "network", expr.PayloadBaseTransportHeader: "transport"}[e.Base]
		return fmt.Sprintf("[ payload load %db @ %s header + %d => reg %d ]", e.Len, base, e.Offset, e.DestRegister)
	case *expr.Range:
		return fmt.Sprintf("[ range eq reg %d %s %s ]", e.Register, words(e.FromData), words(e.ToData))
	case *expr.Numgen:
		return fmt.Sprintf("[ numgen reg %d = inc mod %d ]", e.Register, e.Modulus)
	case *expr.Counter:
		return fmt.Sprintf("[ counter pkts %d bytes %d ]", e.Packets, e.Bytes)
	case *expr.Verdict:
		if e.Kind == expr.VerdictDrop {
			return "[ immediate reg 0 drop ]"
		}
	}
	return fmt.Sprintf("unknown %#v", e)
}

// words prints b as 32-bit little-endian words, zero padded.
func words(b []byte) string {
	var w []string
	for i := 0; i < len(b); i += 4 {
		var p [4]byte
		copy(p[:], b[i:])
		w = append(w, fmt.Sprintf("0x%08x", binary.LittleEndian.Uint32(p[:])))
	}
	return strings.Join(w, " ")
}

func printable(b []byte) string {
	var s strings.Builder
	for _, c := range b {
		if c >= ' ' && c <= '~' {
			s.WriteByte(c)
		} else {
			fmt.Fprintf(&s, `\x%02x`, c)
		}
	}
	return s.String()
}

func TestParseRuleReplace(t *testing.T) {
	r, err := parseRule(`replace rule bridge dravoip_lab pre handle 12 iifname "lm-ua-2" udp dport 30000-30099 counter comment "dravoip:unblock"`)
	if err != nil || r.Handle != 12 || len(r.Exprs) != 7 {
		t.Fatalf("got %+v, %v; want handle 12 and 7 expressions", r, err)
	}
}

func TestParseRuleRejects(t *testing.T) {
	const pre = `add rule bridge dravoip_lab pre iifname "lm-ua-2" `
	for _, cmd := range []string{
		`add rule inet dravoip in ip saddr 10.77.20.22 counter drop comment "dravoip:block"`,
		`insert rule bridge dravoip_lab pre iifname "lm-ua-2" counter drop comment "dravoip:block"`,
		`replace rule bridge dravoip_lab pre handle 0 iifname "lm-ua-2" counter comment "dravoip:unblock"`,
		`replace rule bridge dravoip_lab pre iifname "lm-ua-2" counter comment "dravoip:unblock"`,
		`add rule bridge dravoip_lab pre oifname "lm-ua-2" counter drop comment "dravoip:block"`,
		`add rule bridge dravoip_lab pre iifname "lm-ua-2-and-more" counter drop comment "dravoip:block"`,
		pre + `ip saddr fd00::1 counter drop comment "dravoip:block"`,
		pre + `ip protocol 17 counter drop comment "dravoip:block"`,
		pre + `udp dport 0 counter drop comment "dravoip:block"`,
		pre + `udp dport 30099-30000 counter drop comment "dravoip:block"`,
		pre + `tcp dport 5060 counter drop comment "dravoip:block"`,
		pre + `numgen inc mod 3 == 0 counter drop comment "dravoip:block"`,
		pre + `counter numgen inc mod 2 == 0 drop comment "dravoip:block"`,
		pre + `drop counter comment "dravoip:block"`,
		pre + `counter accept comment "dravoip:block"`,
		pre + `counter drop`,
		pre + `counter drop comment "other:block"`,
		pre + `ip saddr 10.77.20.22 counter drop comment "dravoip:block" log`,
		`add rule bridge dravoip_lab post iifname "lg-worker-a" counter drop comment "dravoip:cut"`,
		`add rule bridge dravoip_lab pre oifname "lg-worker-a" counter drop comment "dravoip:cut"`,
		`add rule bridge dravoip_lab forward oifname "lg-worker-a" counter drop comment "dravoip:cut"`,
		pre + `udp dport 5060 @th,64,32 0x425945 counter drop comment "dravoip:block"`,
		pre + `udp dport 5060 @th,64,32 42594520 counter drop comment "dravoip:block"`,
		pre + `udp dport 5060 @th,0,32 0x42594520 counter drop comment "dravoip:block"`,
		pre + `udp dport 5060 @th,64,136 0x5349502f322e3020323030204f4b0d0a00 counter drop comment "dravoip:block"`,
		pre + `ip daddr 10.77.0.22 @th,64,32 0x42594520 counter drop comment "dravoip:block"`,
	} {
		if r, err := parseRule(cmd); err == nil {
			t.Errorf("parseRule(%q) = %+v, want an error", cmd, r)
		}
	}
}
