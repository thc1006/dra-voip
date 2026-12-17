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
	"math/rand/v2"
	"net/netip"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const wantLabTable = `table bridge dravoip_lab {}
delete table bridge dravoip_lab
table bridge dravoip_lab {
	chain spoof {
		type filter hook prerouting priority -10; policy accept;
		iifname "lm-probe" ether type 0x88b5 accept
		iifname "lm-ua-1" ether type arp arp saddr ip 192.0.2.11 accept
		iifname "lm-ua-1" ether type ip ip saddr 192.0.2.11 accept
		iifname "lm-ua-1" ether type arp arp saddr ip 192.0.2.13 accept
		iifname "lm-ua-1" ether type ip ip saddr 192.0.2.13 accept
		iifname "lm-ua-1" counter drop comment "dravoip:spoof-lm-ua-1"
		iifname "lm-ua-2" ether type arp arp saddr ip 192.0.2.12 accept
		iifname "lm-ua-2" ether type ip ip saddr 192.0.2.12 accept
		iifname "lm-ua-2" counter drop comment "dravoip:spoof-lm-ua-2"
	}
	chain pre {
		type filter hook prerouting priority 0; policy accept;
		iifname "lm-probe" ether type 0x88b5 counter comment "dravoip:probe"
	}
	chain post {
		type filter hook postrouting priority 0; policy accept;
	}
}
`

var labConfig = TableConfig{
	UATaps: []Tap{
		{Name: "lm-ua-1", IPs: []netip.Addr{netip.MustParseAddr("192.0.2.11"), netip.MustParseAddr("192.0.2.13")}},
		{Name: "lm-ua-2", IPs: []netip.Addr{netip.MustParseAddr("192.0.2.12")}},
	},
	ProbeTap: "lm-probe",
}

func TestLabTable(t *testing.T) {
	got := LabTable(labConfig)
	if got != wantLabTable {
		t.Errorf("LabTable:\n%s\nwant:\n%s", got, wantLabTable)
	}
	for hook, n := range map[string]int{"hook prerouting": 2, "hook postrouting": 1} {
		if strings.Count(got, hook) != n {
			t.Errorf("LabTable has %d %q; want %d", strings.Count(got, hook), hook, n)
		}
	}
	for tap, want := range map[string]int{`"lm-ua-1"`: 5, `"lm-ua-2"`: 3} {
		if n := strings.Count(got, "iifname "+tap+" "); n != want {
			t.Errorf("%s has %d rules; want %d", tap, n, want)
		}
	}
}

// testTaps are the taps labText's rules may name.
var testTaps = []string{"lm-ua-1", "lm-ua-2", "lm-probe"}

func TestLabTableLints(t *testing.T) {
	if got, want := labConfig.Taps(), []string{"lm-probe", "lm-ua-1", "lm-ua-2"}; !slices.Equal(got, want) {
		t.Errorf("Taps = %q; want %q", got, want)
	}
	if err := LintTable(LabTable(labConfig), labConfig.Taps()); err != nil {
		t.Errorf("LintTable(LabTable) = %v", err)
	}
}

// TestLabTableWithoutUATaps checks that a table without anti-spoofing
// rules has no chain spoof.
func TestLabTableWithoutUATaps(t *testing.T) {
	if got := LabTable(TableConfig{ProbeTap: "lm-probe"}); strings.Contains(got, "chain spoof") {
		t.Errorf("LabTable without UA taps has chain spoof:\n%s", got)
	}
}

// labText is a lab table with the given rules in its two chains.
func labText(pre, post string) string {
	return "table bridge dravoip_lab {\n\tchain pre {\n\t\ttype filter hook prerouting priority 0; policy accept;\n\t\t" +
		pre + "\n\t}\n\tchain post {\n\t\ttype filter hook postrouting priority 0; policy accept;\n\t\t" +
		post + "\n\t}\n}\n"
}

func TestLintRejects(t *testing.T) {
	if err := LintTable(labText(`iifname "lm-ua-1" accept`, `oifname "lm-ua-1" accept`), testTaps); err != nil {
		t.Fatalf("valid table: %v", err)
	}
	// Either hook also rejects such a rule; the message names the cause.
	if err := LintTable(labText(`iifname "lm-ua-1" oifname "lm-ua-2" drop`, ""), testTaps); err == nil || !strings.Contains(err.Error(), "both interfaces") {
		t.Errorf("both interfaces: LintTable = %v; want an error about both interfaces", err)
	}
	// The tap must be quoted, not a word that merely holds its name.
	if err := LintTable(labText(`iifname apb accept`, ""), []string{"p"}); err == nil {
		t.Errorf("unquoted word holding a tap: LintTable = nil; want an error")
	}
	head := "table bridge dravoip_lab {\n\tchain pre {\n\t\t"
	for name, text := range map[string]string{
		// Tables, commands and blocks.
		"another table":               "table inet host_firewall {\n}\n",
		"default family":              "table dravoip_lab {\n}\n",
		"lab name, netdev":            "table netdev dravoip_lab {\n}\n",
		"no table name":               "table bridge {\n}\n",
		"word after the name":         "delete table bridge dravoip_lab now\n",
		"delete another":              "delete table inet host_firewall\n",
		"destroy":                     "destroy table bridge dravoip_lab\n",
		"list command":                "list table bridge dravoip_lab\n",
		"rule in another table":       "add rule inet host_firewall input accept\n",
		"flush ruleset":               "flush ruleset\n",
		"second table":                labText("", "") + "table bridge other {\n}\n",
		"add with a body":             "add table inet host_firewall {\n\tchain pre {\n\t\ttype filter hook prerouting priority 0; policy accept;\n\t}\n}\n",
		"define with a set":           "define taps = { \"lm-ua-1\" }\n" + labText("", ""),
		"include":                     "table bridge dravoip_lab {\n\tinclude \"/etc/nftables.d/x.nft\"\n}\n",
		"ct helper object":            "table bridge dravoip_lab {\n\tct helper sip { type \"sip\" protocol udp; }\n}\n",
		"chain with two names":        "table bridge dravoip_lab {\n\tchain pre x {\n\t\ttype filter hook prerouting priority 0; policy accept;\n\t}\n}\n",
		"anonymous set":               labText(`iifname { "lm-ua-1", "lm-ua-2" } drop`, ""),
		"unbalanced":                  labText("", "") + "}\n",
		"unclosed":                    "table bridge dravoip_lab {\n",
		"unterminated string":         labText(`iifname "lm-ua-1 accept`, ""),
		"last line without a newline": labText("", "") + "flush ruleset",
		"comment hides a line end":    labText("iifname \"lm-ua-1\" counter # c\n\t\tdrop", ""),
		"backslash before a quote":    labText(`iifname "lm-ua-1" counter comment "a\"; drop # "`, ""),
		"drop before }":               "table bridge dravoip_lab {\n\tchain pre {\n\t\ttype filter hook prerouting priority 0; policy accept;\n\t\tdrop }\n}\n",
		"table command before }":      "table bridge dravoip_lab {\n\tchain pre {\n\t\ttype filter hook prerouting priority 0; policy accept;\n\t\tdelete table bridge dravoip_lab } }",
		"longer tap":                  labText(`iifname "lm-ua-10" accept`, ""),
		"shorter tap":                 labText(`iifname "lm-ua" accept`, ""),
		"oifname then iifname":        labText("oifname \"lm-ua-1\" counter\n\t\tiifname \"lm-ua-1\" counter", ""),
		"iifname then oifname":        labText("", "iifname \"lm-ua-1\" counter\n\t\toifname \"lm-ua-1\" counter"),
		// Chain lines.
		"chain without a hook":   head + "iifname \"lm-ua-1\" counter\n\t}\n}\n",
		"hook after the rule":    head + "oifname \"lm-ua-1\" drop\n\t\ttype filter hook prerouting priority 0; policy accept;\n\t}\n}\n",
		"forward hook":           head + "type filter hook forward priority 0; policy accept;\n\t}\n}\n",
		"priority filter":        head + "type filter hook prerouting priority filter; policy accept;\n\t}\n}\n",
		"priority -300":          head + "type filter hook prerouting priority -300; policy accept;\n\t}\n}\n",
		"priority -10, post":     head + "type filter hook postrouting priority -10; policy accept;\n\t}\n}\n",
		"priority -20":           head + "type filter hook prerouting priority -20; policy accept;\n\t}\n}\n",
		"two hooks":              head + "type filter hook prerouting priority 0;\n\t\ttype filter hook postrouting priority 0;\n\t}\n}\n",
		"policy drop":            head + "type filter hook prerouting priority 0; policy drop;\n\t}\n}\n",
		"policy without a value": head + "type filter hook prerouting priority 0; policy;\n\t}\n}\n",
		"policy accept drop":     head + "type filter hook prerouting priority 0; policy accept drop;\n\t}\n}\n",
		// Interfaces.
		"oifname in prerouting":  labText(`oifname "lm-ua-1" drop`, ""),
		"iifname in postrouting": labText("", `iifname "lm-ua-1" drop`),
		"iifname twice":          labText(`iifname "lm-ua-1" iifname "lm-ua-2" drop`, ""),
		"other tap":              labText(`iifname "eth0" drop`, ""),
		"virbr0":                 labText(`iifname "virbr0" counter drop`, ""),
		"unquoted tap":           labText(`iifname lm-ua-1 accept`, ""),
		"no tap":                 labText(`iifname`, ""),
		"iif":                    labText(`iif "lm-ua-1" accept`, ""),
		"meta iif":               labText(`meta iif "lm-ua-1" accept`, ""),
		// Rules that do not start with a lab tap.
		"counter only":       labText(`counter`, ""),
		"ether type counter": labText(`ether type 0x88b5 counter`, ""),
		"bare accept":        labText(`accept`, ""),
		"bare drop":          labText(`drop`, ""),
		"verdict last":       labText(`counter drop comment "x"`, ""),
		"ibrname with drop":  labText(`ibrname "virbr0" drop`, ""),
		"iifname later":      labText(`counter iifname "lm-ua-1" drop`, ""),
		"broute":             labText(`meta broute set 1`, ""),
		"mark set":           labText(`meta mark set 1`, ""),
		"dscp set":           labText(`ip dscp set cs1`, ""),
		"pkttype set":        labText(`meta pkttype set other`, ""),
		"vlan id set":        labText(`vlan id set 5`, ""),
		"log":                labText(`log prefix "x"`, ""),
		"notrack":            labText(`notrack`, ""),
		"nftrace":            labText(`meta nftrace set 1`, ""),
		// Statements LabTable does not write, after a lab tap.
		"ct":              labText(`iifname "lm-ua-1" ct state established accept`, ""),
		"set after a tap": labText(`iifname "lm-ua-1" meta mark set 1`, ""),
		"log after a tap": labText(`iifname "lm-ua-1" log`, ""),
		"queue":           labText(`iifname "lm-ua-1" queue`, ""),
		"dup":             labText(`iifname "lm-ua-1" dup to 192.0.2.9`, ""),
		"fwd":             labText(`iifname "lm-ua-1" fwd to "lm-ua-2"`, ""),
		"synproxy":        labText(`iifname "lm-ua-1" synproxy mss 1460`, ""),
		"meta ibrname":    labText(`iifname "lm-ua-1" meta ibrname "br0" drop`, ""),
		"reject":          labText(`iifname "lm-ua-1" reject`, ""),
		"continue":        labText(`iifname "lm-ua-1" continue`, ""),
		"return":          labText(`iifname "lm-ua-1" return`, ""),
		"jump":            labText(`iifname "lm-ua-1" jump post`, ""),
		"goto":            labText(`iifname "lm-ua-1" goto post`, ""),
		"quoted value":    labText(`iifname "lm-ua-1" ip saddr "192.0.2.1" accept`, ""),
		"quoted word":     labText(`iifname "lm-ua-1" counter "x" accept`, ""),
		"iiftype":         labText(`iifname "lm-ua-1" iiftype ether counter`, ""),
		"iifgroup":        labText(`iifname "lm-ua-1" iifgroup 1 counter`, ""),
		"ibriport":        labText(`iifname "lm-ua-1" ibriport "x" counter`, ""),
		"ibrvproto":       labText(`iifname "lm-ua-1" ibrvproto 1 counter`, ""),
		"ibrpvid":         labText(`iifname "lm-ua-1" ibrpvid 1 counter`, ""),
		"oiftype":         labText("", `oifname "lm-ua-1" oiftype ether counter`),
		"obriport":        labText("", `oifname "lm-ua-1" obriport "x" counter`),
		"obrname":         labText(`iifname "lm-ua-1" obrname "lab-media" counter`, ""),
	} {
		if err := LintTable(text, testTaps); err == nil {
			t.Errorf("%s: LintTable = nil; want an error", name)
		}
	}
}

func TestLintRuleWords(t *testing.T) {
	for _, w := range []string{"set", "log", "queue", "dup", "fwd", "notrack", "ct", "jump", "goto", "reject", "continue",
		"return", "synproxy", "meta", "mark", "iiftype", "iifgroup", "ibrname", "ibriport", "ibrvproto", "ibrpvid", "oiftype",
		"oifkind", "oifgroup", "obrname", "obriport", "daddr", "ip6", "vlan", "include", "table"} {
		err := LintTable(labText(`iifname "lm-ua-1" counter `+w, ""), testTaps)
		if err == nil || !strings.Contains(err.Error(), "is not used by LabTable") {
			t.Errorf("%s: LintTable = %v; want an error about the word", w, err)
		}
	}
}

func TestLintRejectsTokens(t *testing.T) {
	for _, tok := range []string{"(", ")", "|", "&", "^", "=", "!", "<", ">", ",", "@", "$",
		"1ct", "5accept", "1oifname", "br*drop", "1-ct", "-", "--10", "-0x10", "-ct", "-1-2", ":ct", "\\", "Accept", "0X88B5", "0x88g5", "counter-x", "2001:db8::1", "::ffff:192.0.2.1", "10.0.0.0/8", "192.0.2.0/24"} {
		text := labText(`iifname "lm-ua-1" counter `+tok, "")
		if err := LintTable(text, testTaps); err == nil || !strings.Contains(err.Error(), "is not a lowercase word") {
			t.Errorf("%s: LintTable = %v; want an error about the word", tok, err)
		}
	}
}

// listedLabTable is how nft 1.1.3 lists LabTable's output, trimmed to one
// UA tap: nft -s list drops the implied ether type.
const listedLabTable = `table bridge dravoip_lab {
	chain spoof {
		type filter hook prerouting priority -10; policy accept;
		iifname "lm-probe" ether type 0x88b5 accept
		iifname "lm-ua-1" arp saddr ip 192.0.2.11 accept
		iifname "lm-ua-1" ip saddr 192.0.2.11 accept
		iifname "lm-ua-1" counter drop comment "dravoip:spoof-lm-ua-1"
	}

	chain pre {
		type filter hook prerouting priority 0; policy accept;
		iifname "lm-probe" ether type 0x88b5 counter comment "dravoip:probe"
	}

	chain post {
		type filter hook postrouting priority 0; policy accept;
	}
}
`

func TestLintAccepts(t *testing.T) {
	for name, text := range map[string]string{
		"nft -s list output":  listedLabTable,
		"listed counters":     labText(`iifname "lm-ua-1" counter packets 0 bytes 0 drop comment "dravoip:spoof-lm-ua-1"`, ""),
		"comment line":        "# generated\n" + labText(`iifname "lm-ua-1" accept`, ""),
		"crlf":                strings.ReplaceAll(labText(`iifname "lm-ua-1" accept`, `oifname "lm-ua-1" accept`), "\n", "\r\n"),
		"ct in a comment":     labText(`iifname "lm-ua-1" counter comment "no ct here"`, ""),
		"braces in a comment": labText(`iifname "lm-ua-1" counter comment "{ oifname }"`, ""),
		"nft -a handle":       labText(`iifname "lm-ua-1" counter drop # handle 5`, ""),
		"policy line again":   labText(`policy accept`, ""),
		"empty text":          "",
		"only a delete":       "delete table bridge dravoip_lab\n",
	} {
		if err := LintTable(text, testTaps); err != nil {
			t.Errorf("%s: LintTable = %v; want nil", name, err)
		}
	}
}

func TestLintTapsAndSources(t *testing.T) {
	for _, tap := range []string{"LM-UA-1", "lm-ua-1234567890", "", "lm_ua_1", "lm.ua.1", `a"b`} {
		if err := LintTable(labText(`iifname "lm-ua-1" accept`, ""), []string{"lm-ua-1", tap}); err == nil {
			t.Errorf("tap %q: LintTable = nil; want an error", tap)
		}
	}
	for name, rule := range map[string]string{
		"source prefix":             `iifname "lm-ua-1" ip saddr 192.0.2.0/24 accept`,
		"ARP source prefix":         `iifname "lm-ua-1" arp saddr ip 192.0.2.0/24 accept`,
		"source without an address": `iifname "lm-ua-1" ip saddr`,
		"source word":               `iifname "lm-ua-1" ip saddr counter accept`,
	} {
		if err := LintTable(labText(rule, ""), testTaps); err == nil {
			t.Errorf("%s: LintTable = nil; want an error", name)
		}
	}
}

func TestLabTableBadInput(t *testing.T) {
	ip := netip.MustParseAddr("192.0.2.11")
	for name, c := range map[string]TableConfig{
		"quote in tap":  {UATaps: []Tap{{Name: `a"b`, IPs: []netip.Addr{ip}}}, ProbeTap: "lm-probe"},
		"uppercase tap": {UATaps: []Tap{{Name: "LM-UA-1", IPs: []netip.Addr{ip}}}, ProbeTap: "lm-probe"},
		"long tap":      {UATaps: []Tap{{Name: "lm-ua-1234567890", IPs: []netip.Addr{ip}}}, ProbeTap: "lm-probe"},
		"non-ASCII tap": {UATaps: []Tap{{Name: "lm-ü", IPs: []netip.Addr{ip}}}, ProbeTap: "lm-probe"},
		"IPv6 address":  {UATaps: []Tap{{Name: "lm-ua-1", IPs: []netip.Addr{netip.MustParseAddr("2001:db8::1")}}}, ProbeTap: "lm-probe"},
		"zero address":  {UATaps: []Tap{{Name: "lm-ua-1", IPs: []netip.Addr{{}}}}, ProbeTap: "lm-probe"},
		"no probe tap":  {UATaps: []Tap{{Name: "lm-ua-1", IPs: []netip.Addr{ip}}}},
		"bad probe tap": {UATaps: []Tap{{Name: "lm-ua-1", IPs: []netip.Addr{ip}}}, ProbeTap: "lm probe"},
	} {
		if err := LintTable(LabTable(c), c.Taps()); err == nil {
			t.Errorf("%s: LintTable(LabTable) = nil; want an error", name)
		}
	}
}

// TestLabTableRandom checks that the lint passes every table LabTable
// writes for valid taps, including taps named like nft keywords: 200000
// tables from fixed seeds, or 20000 under the race detector.
func TestLabTableRandom(t *testing.T) {
	n := 25000
	if bi, ok := debug.ReadBuildInfo(); ok && slices.Contains(bi.Settings, debug.BuildSetting{Key: "-race", Value: "true"}) {
		n = 2500
	}
	keywords := []string{"ct", "drop", "accept", "iifname", "oifname", "hook", "policy", "table", "set", "0", "-", "---------------"}
	for shard := range 8 {
		t.Run(strconv.Itoa(shard), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewPCG(1, uint64(shard)))
			name := func() string {
				if rng.IntN(8) == 0 {
					return keywords[rng.IntN(len(keywords))]
				}
				const chars = "abcdefghijklmnopqrstuvwxyz0123456789-"
				b := make([]byte, 1+rng.IntN(15))
				for i := range b {
					b[i] = chars[rng.IntN(len(chars))]
				}
				return string(b)
			}
			for range n {
				c := TableConfig{ProbeTap: name()}
				for range rng.IntN(7) {
					ip := netip.AddrFrom4([4]byte{byte(rng.IntN(256)), byte(rng.IntN(256)), byte(rng.IntN(256)), byte(rng.IntN(256))})
					c.UATaps = append(c.UATaps, Tap{Name: name(), IPs: []netip.Addr{ip}})
				}
				if err := LintTable(LabTable(c), c.Taps()); err != nil {
					t.Fatalf("%+v: %v", c, err)
				}
			}
		})
	}
}

func TestLintInjection(t *testing.T) {
	for _, cmd := range []string{
		`add rule bridge dravoip_lab pre iifname "lm-ua-1" ip saddr 10.77.0.21 ip daddr 10.77.0.11 udp dport 20000-20255 counter drop comment "dravoip:block"`,
		`add rule bridge dravoip_lab pre iifname "lm-worker-a" ip saddr 10.77.0.11 ip daddr 10.77.0.22 udp sport 20000-20255 counter drop comment "dravoip:pre-block"`,
		`add rule bridge dravoip_lab pre iifname "lm-ua-1" ip saddr 10.77.0.21 udp dport 20000-20255 numgen inc mod 2 == 0 counter drop comment "dravoip:block"`,
		`replace rule bridge dravoip_lab pre handle 12 iifname "lm-ua-2" ip saddr 10.77.0.22 udp dport 20000 counter comment "dravoip:hold"`,
		`add rule bridge dravoip_lab pre iifname "lm-cp" ip daddr 10.77.0.22 udp dport 5060 @th,64,32 0x42594520 counter drop comment "dravoip:bye-b"`,
		`add rule bridge dravoip_lab pre iifname "lm-ua-2" udp sport 5060 @th,64,128 0x5349502f322e3020323030204f4b0d0a counter drop comment "dravoip:ok-b"`,
		`add rule bridge dravoip_lab pre iifname "lg-worker-a" counter drop comment "dravoip:cut-worker-a"`,
		`add rule bridge dravoip_lab post oifname "lg-worker-a" counter drop comment "dravoip:cut-worker-a-in"`,
		`replace rule bridge dravoip_lab post handle 9 oifname "lm-worker-b" counter comment "dravoip:cut-worker-b-in"`,
		`add rule bridge dravoip_lab pre iifname "lm-worker-c" counter drop comment "dravoip:cut-worker-c"`,
		`add rule bridge dravoip_lab post oifname "lg-worker-c" counter drop comment "dravoip:cut-worker-c-in"`,
		`list table bridge dravoip_lab`,
	} {
		if err := LintInjection(cmd); err != nil {
			t.Errorf("LintInjection(%s) = %v", cmd, err)
		}
	}
	for _, cmd := range []string{
		`add rule inet dravoip in ip saddr 10.77.0.21 counter drop`,
		`add rule bridge dravoip_lab post iifname "lm-ua-1" counter drop`,
		`delete table bridge dravoip_lab`,
		`add rule bridge dravoip_lab pre iifname "eth0" counter drop`,
		`add rule bridge dravoip_lab pre iifname lm-ua-1 counter drop`,
		`add rule bridge dravoip_lab pre iifname "lm-ua-1" oifname "lm-ua-2" counter drop`,
		`add rule bridge dravoip_lab pre iifname "lm-ua-1" ct state new drop`,
		`add rule bridge dravoip_lab pre iifname "lm-ua-1" jump other`,
		`add rule bridge dravoip_lab pre iifname "lm-ua-1" ip6 saddr ::1 drop`,
		`add rule bridge dravoip_lab pre iifname "lm-ua-1" ip saddr 10.77.0.21/24 drop`,
		`add rule bridge dravoip_lab pre iifname "lm-ua-1" udp dport 0-70000 drop`,
		`add rule bridge dravoip_lab pre iifname "lm-ua-1" numgen inc mod 3 == 0 drop`,
		`add rule bridge dravoip_lab pre iifname "lm-ua-1" drop comment "other"`,
		`add rule bridge dravoip_lab pre iifname "lm-ua-1" ip saddr`,
		`replace rule bridge dravoip_lab pre handle x iifname "lm-ua-1" counter`,
		`add rule bridge dravoip_lab pre iifname "lm-ua-1" ip saddr ::1 drop`,
		`add rule bridge dravoip_lab pre iifname "lm-ua-1" ip daddr ::ffff:10.77.0.11 drop`,
		"add rule bridge dravoip_lab pre iifname \"lm-ua-1\" counter\nflush ruleset",
		"add rule bridge dravoip_lab pre iifname \"lm-ua-1\" counter\rdrop",
		`add rule bridge dravoip_lab pre iifname "lm-ua-1" udp dport 20255-20000 drop`,
		`add rule bridge dravoip_lab pre iifname "lm-ua-1" udp dport 20000- drop`,
		`add rule bridge dravoip_lab pre iifname "lm-ua-1"`,
		`add rule bridge dravoip_lab pre iifname "lm-cp" udp dport 5060 @th,64,32 0x4259452 drop`,
		`add rule bridge dravoip_lab pre iifname "lm-cp" udp dport 5060 @th,64,32 0x425945200 drop`,
		`add rule bridge dravoip_lab pre iifname "lm-cp" udp dport 5060 @th,64,32 0x4259452G drop`,
		`add rule bridge dravoip_lab pre iifname "lm-cp" udp dport 5060 @th,64,32 0X42594520 drop`,
		`add rule bridge dravoip_lab pre iifname "lm-cp" udp dport 5060 @th,64,12 0x425 drop`,
		`add rule bridge dravoip_lab pre iifname "lm-cp" udp dport 5060 @th,64,136 0x5349502f322e3020323030204f4b0d0a00 drop`,
		`add rule bridge dravoip_lab pre iifname "lm-cp" udp dport 5060 @th,0,32 0x42594520 drop`,
		`add rule bridge dravoip_lab pre iifname "lm-cp" udp dport 5060 @nh,64,32 0x42594520 drop`,
		`add rule bridge dravoip_lab pre iifname "lm-cp" udp dport 5060 @th,64,+32 0x42594520 drop`,
		`add rule bridge dravoip_lab pre iifname "lm-cp" udp dport 5060 @th,64,32 drop`,
		`add rule bridge dravoip_lab pre iifname "lm-cp" udp dport 5060 @th,64,0 0x drop`,
		`add rule bridge dravoip_lab pre iifname "lm-cp" ip daddr 10.77.0.22 @th,64,32 0x42594520 counter drop`,
		`add rule bridge dravoip_lab pre iifname "lm-cp" @th,64,32 0x42594520 udp dport 5060 counter drop`,
		`add rule bridge dravoip_lab pre iifname "lm-cp" udp dport 5060 counter @th,64,32 0x42594520 drop`,
		`add rule bridge dravoip_lab pre iifname "lm-cp" udp dport 5060 @th,64,32 0x42594520 @th,64,32 0x42594520 drop`,
		`add rule bridge dravoip_lab pre iifname "lm-cp" udp dport 5060 @th,64,32 0x42594520 ip daddr 10.77.0.22 drop`,
		`add rule bridge dravoip_lab pre iifname "lm-cp" udp dport 5060 @th,64,32 0x42594520 udp sport 5060 drop`,
		`add rule bridge dravoip_lab post iifname "lg-worker-a" counter drop`,
		`add rule bridge dravoip_lab pre oifname "lg-worker-a" counter drop`,
		`add rule bridge dravoip_lab forward oifname "lg-worker-a" counter drop`,
		`add rule bridge dravoip_lab post oifname "virbr0" counter drop`,
	} {
		if err := LintInjection(cmd); err == nil {
			t.Errorf("LintInjection(%s) = nil, want an error", cmd)
		}
	}
}
