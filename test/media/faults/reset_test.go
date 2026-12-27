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
	"encoding/json"
	"slices"
	"testing"
)

// auditMsg is a netlink message of type typ with text, padded to 4 bytes.
func auditMsg(typ uint16, text string) []byte {
	b := binary.NativeEndian.AppendUint32(nil, uint32(16+len(text)))
	b = binary.NativeEndian.AppendUint16(b, typ)
	b = append(b, make([]byte, 10)...)
	b = append(b, text...)
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

func TestAuditOps(t *testing.T) {
	rec := func(table, op string) []byte {
		return auditMsg(auditNetfilterCfg, "audit(1765700000.123:42): table="+table+" family=1 entries=1 op="+op+" pid=7 subj=unconfined comm=\"nft\"")
	}
	var b []byte
	for _, m := range [][]byte{
		rec(probeTable, "nft_register_table"),
		rec("dravoip", "nft_reset_obj"),
		auditMsg(1300, "audit(1765700000.123:43): table=dravoip_probe family=1 entries=1 op=nft_reset_rule "),
		rec(probeTable, "nft_reset_obj"),
		rec(probeTable, "nft_reset_rule"),
	} {
		b = append(b, m...)
	}
	cut := rec(probeTable, "nft_reset_setelem")
	ops := auditOps(append(b, cut[:20]...), probeTable, []string{"earlier"})
	if want := []string{"earlier", "nft_register_table", "nft_reset_obj", "nft_reset_rule"}; !slices.Equal(ops, want) {
		t.Errorf("auditOps = %q, want %q", ops, want)
	}
	if m := missing(ops); !slices.Equal(m, []string{"nft_reset_setelem"}) {
		t.Errorf("missing = %q, want nft_reset_setelem", m)
	}
}

func TestReportJSON(t *testing.T) {
	for _, tc := range []struct {
		name string
		ops  []string
		want string
	}{
		{"no record", nil, `{"auditEnabled":false,"ops":[],"missing":["nft_reset_obj","nft_reset_rule","nft_reset_setelem"]}`},
		{"every record", ResetOps, `{"auditEnabled":false,"ops":["nft_reset_obj","nft_reset_rule","nft_reset_setelem"],"missing":[]}`},
	} {
		if b, err := json.Marshal(report(false, tc.ops)); err != nil || string(b) != tc.want {
			t.Errorf("%s: %s, %v; want %s", tc.name, b, err, tc.want)
		}
	}
}
