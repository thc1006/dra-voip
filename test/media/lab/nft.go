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

package lab

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Tap is a UA VM's tap and the only source addresses it may send from.
type Tap struct {
	Name string
	IPs  []netip.Addr
}

// TableConfig names the taps of the lab's bridge table.
type TableConfig struct {
	UATaps []Tap
	// ProbeTap is where the frame that proves the counter works comes in.
	ProbeTap string
}

// LabTable returns an nft -f script that replaces table bridge dravoip_lab
// and no other table. Rules match taps by name, since iif and oif bind the
// ifindex at load time and a recreated tap gets a new one. The
// anti-spoofing rules of UATaps go in chain spoof, which runs before chain
// pre: their accept ends only spoof, so the injections a run adds to pre
// still see each frame a UA sends. It does not check its input: LintTable
// rejects bad names and addresses.
func LabTable(c TableConfig) string {
	var b strings.Builder
	b.WriteString("table bridge dravoip_lab {}\ndelete table bridge dravoip_lab\ntable bridge dravoip_lab {\n")
	// 0x88b5 is the IEEE 802 local experimental EtherType. The probe
	// frame comes first in each chain so that no drop rule can hide it.
	if len(c.UATaps) > 0 {
		b.WriteString("\tchain spoof {\n\t\ttype filter hook prerouting priority -10; policy accept;\n")
		fmt.Fprintf(&b, "\t\tiifname \"%s\" ether type 0x88b5 accept\n", c.ProbeTap)
		for _, t := range c.UATaps {
			for _, ip := range t.IPs {
				fmt.Fprintf(&b, "\t\tiifname \"%s\" ether type arp arp saddr ip %s accept\n", t.Name, ip)
				fmt.Fprintf(&b, "\t\tiifname \"%s\" ether type ip ip saddr %s accept\n", t.Name, ip)
			}
			fmt.Fprintf(&b, "\t\tiifname \"%s\" counter drop comment \"dravoip:spoof-%s\"\n", t.Name, t.Name)
		}
		b.WriteString("\t}\n")
	}
	b.WriteString("\tchain pre {\n\t\ttype filter hook prerouting priority 0; policy accept;\n")
	fmt.Fprintf(&b, "\t\tiifname \"%s\" ether type 0x88b5 counter comment \"dravoip:probe\"\n", c.ProbeTap)
	b.WriteString("\t}\n\tchain post {\n\t\ttype filter hook postrouting priority 0; policy accept;\n\t}\n}\n")
	return b.String()
}

// Taps returns the names LabTable matches, for LintTable.
func (c TableConfig) Taps() []string {
	taps := []string{c.ProbeTap}
	for _, t := range c.UATaps {
		taps = append(taps, t.Name)
	}
	return taps
}

// ruleWords are the words LabTable's rules use after the tap.
var ruleWords = []string{"ether", "type", "arp", "ip", "saddr", "counter", "packets", "bytes", "comment", "accept", "drop"}

// LintTable rejects nft text that could act on anything but taps, each 1
// to 15 lowercase letters, digits or hyphens. It allows only table bridge
// dravoip_lab, alone or after add, create, delete or flush; chains in it
// with the line type filter hook prerouting or postrouting priority 0, or
// prerouting priority -10, and policy accept; and rules that start with
// iifname or oifname and one of taps, never use both, and then use only
// ether type, arp or ip saddr with an IPv4 address, counter with its
// packets and bytes, comment, accept and drop, so that nothing such as
// set, log, queue, dup, fwd, notrack, ct or a jump can rewrite frames or
// reach other bridges. Outside quotes every word must be lowercase
// letters, digits and _, a decimal, negative decimal or 0x number, or an
// IPv4 address. It does not check that the table is loaded
// or that LabTable's anti-spoofing rules are there: an empty text passes,
// and so does a rule that accepts all from a tap.
func LintTable(text string, taps []string) error {
	for _, t := range taps {
		if len(t) == 0 || len(t) > 15 || !allBytes(t, func(c byte) bool { return isLower(c) || isDigit(c) || c == '-' }) {
			return fmt.Errorf("tap %q is not 1 to 15 lowercase letters, digits or hyphens", t)
		}
	}
	toks, err := lexNFT(text)
	if err != nil {
		return err
	}
	var (
		depth int // 0 top level, 1 table, 2 chain
		ch    lintChain
		stmt  []string
	)
	end := func() error {
		defer func() { stmt = stmt[:0] }()
		if len(stmt) == 0 {
			return nil
		}
		if err := lintStatement(stmt, depth, &ch, taps); err != nil {
			return fmt.Errorf("%w: %s", err, strings.Join(stmt, " "))
		}
		return nil
	}
	for _, t := range toks {
		switch t {
		case ";", "\n":
			if err := end(); err != nil {
				return err
			}
		case "{":
			switch {
			case depth == 0 && len(stmt) > 0 && stmt[0] == "table":
				if err := end(); err != nil {
					return err
				}
			case depth == 1 && len(stmt) == 2 && stmt[0] == "chain":
				stmt = stmt[:0]
			default:
				return fmt.Errorf("only table and chain blocks are allowed: %s {", strings.Join(stmt, " "))
			}
			ch = lintChain{}
			depth++
		case "}":
			if err := end(); err != nil {
				return err
			}
			if depth == 0 {
				return errors.New("unbalanced }")
			}
			if depth == 2 {
				if err := ch.check(); err != nil {
					return err
				}
			}
			depth--
		default:
			stmt = append(stmt, t)
		}
	}
	if err := end(); err != nil {
		return err
	}
	if depth != 0 {
		return errors.New("unclosed {")
	}
	return nil
}

// injectionComment is the comment of an injected rule, which names it.
var injectionComment = regexp.MustCompile(`^"dravoip:[a-z0-9-]+"$`)

// LintInjection rejects an nft command that does more than the lab's
// injections: add rule, or replace rule by its handle, in chain pre or
// post of table bridge dravoip_lab, or list table bridge dravoip_lab. A
// rule matches, in pre iifname and in post oifname, a lab VM's tap on
// lab-media or lab-mgmt, then only ip saddr or daddr with an IPv4
// address, udp sport or dport with a port or a range, then once, right
// after a udp match, the first bytes of the UDP payload (udpPayload),
// numgen inc mod 2 == 0, counter, drop, and comment "dravoip:<id>". A
// command is one line of printable ASCII, as nft -i reads one per line.
func LintInjection(cmd string) error {
	if strings.ContainsFunc(cmd, func(r rune) bool { return r < ' ' && r != '\t' || r > '~' }) {
		return fmt.Errorf("%q is not one line of printable text", cmd)
	}
	f := strings.Fields(cmd)
	table := []string{"rule", "bridge", "dravoip_lab"}
	iface := map[string]string{"pre": "iifname", "post": "oifname"}
	var rule []string
	switch {
	case slices.Equal(f, []string{"list", "table", "bridge", "dravoip_lab"}):
		return nil
	case len(f) > 5 && f[0] == "add" && slices.Equal(f[1:4], table) && iface[f[4]] != "":
		rule = f[5:]
	case len(f) > 7 && f[0] == "replace" && slices.Equal(f[1:4], table) && iface[f[4]] != "" && f[5] == "handle" && allBytes(f[6], isDigit):
		rule = f[7:]
	default:
		return fmt.Errorf("%q is not add rule, replace rule or list table in bridge dravoip_lab", cmd)
	}
	taps := labTaps()
	for _, vm := range G0b().Names() {
		taps = append(taps, MgmtTap(vm))
	}
	if len(rule) < 3 || rule[0] != iface[f[4]] || !slices.ContainsFunc(taps, func(t string) bool { return rule[1] == strconv.Quote(t) }) {
		return fmt.Errorf("%q does not start with %s and a lab tap, or has nothing after it", cmd, iface[f[4]])
	}
	rest := slices.Concat(rule[2:], []string{"", "", "", "", ""}) // room to look ahead
	payload := false
	for i := 0; i < len(rule)-2; i++ {
		w, ok := rest[i], false
		switch w {
		case "ip":
			a, err := netip.ParseAddr(rest[i+2])
			ok = !payload && (rest[i+1] == "saddr" || rest[i+1] == "daddr") && err == nil && a.Is4()
			i += 2
		case "udp":
			ok = !payload && (rest[i+1] == "sport" || rest[i+1] == "dport") && ports(rest[i+2])
			i += 2
		case "numgen":
			ok = slices.Equal(rest[i+1:i+6], []string{"inc", "mod", "2", "==", "0"})
			i += 5
		case "comment":
			ok = injectionComment.MatchString(rest[i+1])
			i++
		case "counter", "drop":
			ok = true
		default:
			// Without udp, @th also matches TCP and ICMP.
			ok = !payload && i >= 3 && rest[i-3] == "udp" && udpPayload(w, rest[i+1])
			payload = true
			i++
		}
		if !ok {
			return fmt.Errorf("%q has a %s that no injection needs", cmd, w)
		}
	}
	return nil
}

// udpPayload reports whether w and v match the first 1 to 16 bytes of
// the UDP payload, such as a SIP start line, as @th,64,<bits> 0x<hex>:
// one nft register holds 16 bytes.
func udpPayload(w, v string) bool {
	bits, ok := strings.CutPrefix(w, "@th,64,")
	n, err := strconv.Atoi(bits)
	hex, isHex := strings.CutPrefix(v, "0x")
	return ok && isHex && err == nil && allBytes(bits, isDigit) && n%8 == 0 && n >= 8 && n <= 128 &&
		len(hex) == n/4 && allBytes(hex, func(c byte) bool { return isDigit(c) || c >= 'a' && c <= 'f' })
}

// ports reports whether s is a port, 1 to 65535, or a range lo-hi of
// them with lo not above hi.
func ports(s string) bool {
	lo, hi, found := strings.Cut(s, "-")
	if !found {
		hi = lo
	}
	l, err1 := strconv.Atoi(lo)
	h, err2 := strconv.Atoi(hi)
	return err1 == nil && err2 == nil && allBytes(lo+hi, isDigit) && l >= 1 && l <= h && h <= 65535
}

// lintChain is what a chain declared by the time its } is read: nft
// accepts the hook after the rules.
type lintChain struct {
	hook    string
	in, out bool
}

func (c lintChain) check() error {
	switch {
	case c.hook == "":
		return errors.New("chain without type filter hook prerouting or postrouting and a priority")
	case c.hook == "prerouting" && c.out:
		return errors.New("oifname in a prerouting chain, which has no output interface")
	case c.hook == "postrouting" && c.in:
		return errors.New("iifname in a postrouting chain, which has no input interface")
	}
	return nil
}

func lintStatement(s []string, depth int, ch *lintChain, taps []string) error {
	switch depth {
	case 0:
		if slices.Contains([]string{"add", "create", "delete", "flush"}, s[0]) {
			s = s[1:]
		}
		if !slices.Equal(s, []string{"table", "bridge", "dravoip_lab"}) {
			return errors.New("not a command on table bridge dravoip_lab")
		}
		return nil
	case 1:
		return errors.New("only chains may be declared in the table")
	}
	switch {
	case len(s) == 6 && slices.Equal(s[:3], []string{"type", "filter", "hook"}) && (s[3] == "prerouting" || s[3] == "postrouting") &&
		s[4] == "priority" && (s[5] == "0" || s[3] == "prerouting" && s[5] == "-10"):
		if ch.hook != "" {
			return errors.New("a second hook line")
		}
		ch.hook = s[3]
		return nil
	case slices.Equal(s, []string{"policy", "accept"}):
		return nil
	case s[0] != "iifname" && s[0] != "oifname":
		return errors.New("a rule must start with iifname or oifname")
	case len(s) < 2 || s[1][0] != '"' || !slices.Contains(taps, s[1][1:len(s[1])-1]):
		return errors.New("a rule must name one of the lab taps")
	}
	for i := 2; i < len(s); i++ {
		switch t := s[i]; {
		case t == "iifname" || t == "oifname":
			return errors.New("matches both interfaces, which neither prerouting nor postrouting has")
		case t[0] == '"':
			if s[i-1] != "comment" {
				return errors.New("a quoted string may only follow iifname, oifname or comment")
			}
		case t[0] >= 'a' && t[0] <= 'z' || t[0] == '_':
			if !slices.Contains(ruleWords, t) {
				return fmt.Errorf("%s is not used by LabTable", t)
			}
		}
		if s[i] == "saddr" {
			rest := slices.Concat(s[i+1:], []string{""}) // "" for a missing address
			if rest[0] == "ip" {
				rest = rest[1:] // arp saddr ip
			}
			if a, err := netip.ParseAddr(rest[0]); err != nil || !a.Is4() {
				return errors.New("saddr needs an IPv4 address")
			}
		}
	}
	ch.in, ch.out = ch.in || s[0] == "iifname", ch.out || s[0] == "oifname"
	return nil
}

// lexNFT splits nft text into words, whole quoted strings and the
// separators {, }, ; and line ends. A # outside quotes starts a comment.
// Every other word must pass bareOK, so that no keyword can hide in one,
// as ct does in 1ct or (ct.
func lexNFT(text string) ([]string, error) {
	toks := make([]string, 0, len(text)/4)
	for i := 0; i < len(text); {
		switch c := text[i]; {
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case c == '#':
			for i < len(text) && text[i] != '\n' {
				i++
			}
		case c == '"':
			j := strings.IndexAny(text[i+1:], "\"\n")
			if j < 0 || text[i+1+j] != '"' {
				return nil, errors.New("unterminated string")
			}
			toks = append(toks, text[i:i+j+2])
			i += j + 2
		case strings.IndexByte("{};\n", c) >= 0:
			toks = append(toks, text[i:i+1])
			i++
		default:
			j := i
			for j < len(text) && !isSep(text[j]) {
				j++
			}
			if !bareOK(text[i:j]) {
				return nil, fmt.Errorf("%q is not a lowercase word, a number or an IPv4 address", text[i:j])
			}
			toks = append(toks, text[i:j])
			i = j
		}
	}
	return toks, nil
}

// bareOK reports whether w is a word of lowercase letters, digits and _
// that starts with a letter or _, a decimal, negative decimal or 0x
// number, or an IPv4 address.
func bareOK(w string) bool {
	switch {
	case isLower(w[0]) || w[0] == '_':
		return allBytes(w, func(c byte) bool { return isLower(c) || isDigit(c) || c == '_' })
	case allBytes(strings.TrimPrefix(w, "-"), isDigit) && w != "-":
		return true
	case len(w) > 2 && w[:2] == "0x":
		return allBytes(w[2:], func(c byte) bool { return isDigit(c) || c >= 'a' && c <= 'f' })
	}
	a, err := netip.ParseAddr(w)
	return err == nil && a.Is4()
}

func isSep(c byte) bool {
	switch c {
	case ' ', '\t', '\r', '\n', '{', '}', ';', '"', '#':
		return true
	}
	return false
}

func isLower(c byte) bool { return c >= 'a' && c <= 'z' }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func allBytes(s string, ok func(byte) bool) bool {
	for i := range len(s) {
		if !ok(s[i]) {
			return false
		}
	}
	return true
}
