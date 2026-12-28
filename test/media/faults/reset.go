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

package faults

import (
	"encoding/binary"
	"fmt"
	"io"
	"regexp"
	"slices"
)

// ResetOps are the audit ops of the three nftables resets that zero a
// counter in place and keep its handle (linux v6.12 kernel/auditsc.c,
// audit_nfcfgs): a named counter, a rule's counter, a set element's.
var ResetOps = []string{"nft_reset_obj", "nft_reset_rule", "nft_reset_setelem"}

// The reset probe's table: a named counter, a counter in a set element
// and a rule's counter, none of them zero, and the three resets.
const (
	probeTable  = "dravoip_probe"
	probeScript = `table inet dravoip_probe {
	counter media-a { packets 5 bytes 500; }
	set s { type ipv4_addr; counter; elements = { 10.0.0.1 counter packets 3 bytes 300 }; }
	chain c {
		counter packets 7 bytes 700
		counter name "media-a"
	}
}
`
)

var probeResets = [][]string{
	{"reset", "counters", "table", "inet", probeTable},
	{"reset", "rules", "table", "inet", probeTable},
	{"reset", "element", "inet", probeTable, "s", "{ 10.0.0.1 }"},
}

// probeSteps are the probe's nft arguments: make the table from
// probeScript on stdin, the resets, and the delete.
func probeSteps() [][]string {
	steps := append([][]string{{"-f", "-"}}, probeResets...)
	return append(steps, []string{"delete", "table", "inet", probeTable})
}

// PrintProbe writes what ProbeResets runs with nft, and changes nothing.
func PrintProbe(w io.Writer, nft string) error {
	for _, args := range probeSteps() {
		if _, err := fmt.Fprintf(w, "%s %q\n", nft, args); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "with stdin:\n%s", probeScript)
	return err
}

// ResetReport is what the reset probe saw: whether audit was on, and the
// op of each NETFILTER_CFG record of its table, in order. Missing are the
// ResetOps that no record had.
type ResetReport struct {
	AuditEnabled bool     `json:"auditEnabled"`
	Ops          []string `json:"ops"`
	Missing      []string `json:"missing"`
}

// auditNetfilterCfg is AUDIT_NETFILTER_CFG, a netfilter change record.
const auditNetfilterCfg = 1325

var nfcfg = regexp.MustCompile(`^audit\([0-9.:]+\): table=(\S+) family=[0-9]+ entries=[0-9]+ op=(\S+) `)

// auditOps appends to ops the op of each NETFILTER_CFG record of table in
// b, netlink messages of the audit log group; it stops at a cut message.
func auditOps(b []byte, table string, ops []string) []string {
	for len(b) >= 16 {
		n := int(binary.NativeEndian.Uint32(b))
		if n < 16 || n > len(b) {
			break
		}
		m := nfcfg.FindSubmatch(b[16:n])
		if binary.NativeEndian.Uint16(b[4:]) == auditNetfilterCfg && m != nil && string(m[1]) == table {
			ops = append(ops, string(m[2]))
		}
		b = b[(n+3)&^3:]
	}
	return ops
}

// report returns the report of ops, its lists never null in JSON.
func report(audit bool, ops []string) ResetReport {
	return ResetReport{AuditEnabled: audit, Ops: append([]string{}, ops...), Missing: missing(ops)}
}

// missing returns the ResetOps not in ops.
func missing(ops []string) []string {
	m := []string{}
	for _, op := range ResetOps {
		if !slices.Contains(ops, op) {
			m = append(m, op)
		}
	}
	return m
}
