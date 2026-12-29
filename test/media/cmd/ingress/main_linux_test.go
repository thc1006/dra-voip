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
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/nat"
)

// fakeKernel has two flows of ports 20000 to 20003 and one beside them. Each
// deletion leaves it the last again of the first back flows it got.
func fakeKernel(rules *string, ms *[]nat.Mapping, back int) kernel {
	flow := func(remote string) nat.Mapping {
		return nat.Mapping{Inner: netip.MustParseAddrPort("10.77.0.25:4000"), Remote: netip.MustParseAddrPort(remote)}
	}
	*ms = []nat.Mapping{flow("10.77.0.9:20000"), flow("10.77.0.9:20004"), flow("10.77.0.9:20002")}
	return kernel{
		load:  func(r string) error { *rules = r; return nil },
		flows: func() ([]nat.Mapping, error) { return slices.Clone(*ms), nil },
		delete: func(gone []nat.Mapping) error {
			*ms = slices.DeleteFunc(*ms, func(m nat.Mapping) bool { return slices.Contains(gone, m) })
			if back > 0 {
				back--
				*ms = append(*ms, gone[len(gone)-1])
			}
			return nil
		},
	}
}

func TestIngress(t *testing.T) {
	block := []string{"-public", "10.77.0.9", "-first", "20000", "-last", "20003"}
	for _, tc := range []struct {
		name          string
		args          []string
		back          int
		code          int
		rule          string
		deleted, left int
	}{
		{"forward", append(slices.Clone(block), "-to", "10.77.0.12"), 0, 0, "dnat to 10.77.0.12\n", 0, 2},
		{"revoke", block, 0, 0, "counter drop\n", 2, 0},
		{"revoke with a packet on its way", block, 2, 0, "counter drop\n", 4, 0},
		{"revoke that leaves a flow", block, 9, 1, "counter drop\n", 4, 1},
	} {
		var rules string
		var ms []nat.Mapping
		var out, stderr strings.Builder
		if code := run(tc.args, &out, &stderr, fakeKernel(&rules, &ms, tc.back)); code != tc.code {
			t.Errorf("%s: exit %d, want %d: %s", tc.name, code, tc.code, &stderr)
		}
		var r record
		if err := json.Unmarshal([]byte(out.String()), &r); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		if !strings.Contains(rules, tc.rule) || len(r.Deleted) != tc.deleted || len(r.Left) != tc.left || r.At.IsZero() {
			t.Errorf("%s: %+v after the rules %s\nwant %d flows deleted and %d left, and a rule with %q", tc.name, r, rules, tc.deleted, tc.left, tc.rule)
		}
		if !slices.ContainsFunc(ms, func(m nat.Mapping) bool { return m.Remote.Port() == 20004 }) {
			t.Errorf("%s: the flow of another range is gone: %+v", tc.name, ms)
		}
	}
}

func TestIngressErrors(t *testing.T) {
	block := []string{"-public", "10.77.0.9", "-first", "20000", "-last", "20003"}
	boom := errors.New("boom")
	for name, fail := range map[string]func(*kernel){
		"load":   func(k *kernel) { k.load = func(string) error { return boom } },
		"flows":  func(k *kernel) { k.flows = func() ([]nat.Mapping, error) { return nil, boom } },
		"delete": func(k *kernel) { k.delete = func([]nat.Mapping) error { return boom } },
	} {
		var rules string
		var ms []nat.Mapping
		var out, stderr strings.Builder
		k := fakeKernel(&rules, &ms, 0)
		fail(&k)
		if code := run(block, &out, &stderr, k); code != 1 || !strings.Contains(stderr.String(), "boom") {
			t.Errorf("%s fails: exit %d, %q; want 1 and its error", name, code, &stderr)
		}
	}
	for _, args := range [][]string{nil, {"-public", "10.77.0.9"}, {"-public", "::1", "-first", "1", "-last", "2"},
		{"-public", "10.77.0.9", "-first", "1", "-last", "65537"}, append(slices.Clone(block), "x"), append(slices.Clone(block), "-to", "x")} {
		if code := run(args, &strings.Builder{}, &strings.Builder{}, kernel{}); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
}
