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

package kamailiocfg_test

import (
	"bytes"
	"maps"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestVariantSets(t *testing.T) {
	g := topology.G0a()
	if got := (kamailiocfg.Variant{}).Topology(g); !maps.Equal(got.Sets, g.Sets) {
		t.Errorf("M01's sets = %v, want the topology's %v", got.Sets, g.Sets)
	}
	same := kamailiocfg.Variant{SameRelay: true}.Topology(g)
	if want := map[string]int{"ua-a": 1, "ua-b": 1, "ua-c": 1, "ua-d": 1}; !maps.Equal(same.Sets, want) {
		t.Errorf("same-relay sets = %v, want %v", same.Sets, want)
	}
	if !maps.Equal(g.Sets, topology.G0a().Sets) {
		t.Errorf("the variant changed the topology it was given: %v", g.Sets)
	}
	var b bytes.Buffer
	if err := kamailiocfg.WriteSets(&b, same); err != nil {
		t.Fatal(err)
	}
	if want := `if ($fU == "ua-d") { $var(set) = 1; }`; !strings.Contains(b.String(), want) {
		t.Errorf("g0-sets.cfg has no %s:\n%s", want, b.String())
	}
}

func TestWriteVariant(t *testing.T) {
	for _, tc := range []struct {
		name string
		v    kamailiocfg.Variant
		want string
	}{{
		name: "M01",
		want: "# Generated for the call's variant; do not edit.\n" +
			"#!define G0_OFFER_FLAGS \"replace-origin\"\n" +
			"#!define G0_ANSWER_FLAGS \"replace-origin\"\n",
	}, {
		name: "echo",
		v:    kamailiocfg.Variant{OfferFlags: []string{kamailiocfg.EchoBackwards}},
		want: "# Generated for the call's variant; do not edit.\n" +
			"#!define G0_OFFER_FLAGS \"replace-origin media-echo=backwards\"\n" +
			"#!define G0_ANSWER_FLAGS \"replace-origin\"\n",
	}, {
		name: "transcoding",
		v:    kamailiocfg.Variant{OfferFlags: []string{kamailiocfg.ForceTranscoding}},
		want: "# Generated for the call's variant; do not edit.\n" +
			"#!define G0_OFFER_FLAGS \"replace-origin force-transcoding\"\n" +
			"#!define G0_ANSWER_FLAGS \"replace-origin\"\n",
	}, {
		name: "strict source both ways",
		v:    kamailiocfg.Variant{OfferFlags: []string{"strict-source"}, AnswerFlags: []string{"strict-source", "endpoint-learning-off"}},
		want: "# Generated for the call's variant; do not edit.\n" +
			"#!define G0_OFFER_FLAGS \"replace-origin strict-source\"\n" +
			"#!define G0_ANSWER_FLAGS \"replace-origin strict-source endpoint-learning-off\"\n",
	}, {
		name: "no relay",
		v:    kamailiocfg.Variant{NoRelay: true},
		want: "# Generated for the call's variant; do not edit.\n" +
			"#!define G0_OFFER_FLAGS \"replace-origin\"\n" +
			"#!define G0_ANSWER_FLAGS \"replace-origin\"\n" +
			"#!define G0_NO_RELAY\n",
	}, {
		name: "answer only",
		v:    kamailiocfg.Variant{AnswerOnly: true},
		want: "# Generated for the call's variant; do not edit.\n" +
			"#!define G0_OFFER_FLAGS \"replace-origin\"\n" +
			"#!define G0_ANSWER_FLAGS \"replace-origin\"\n" +
			"#!define G0_ANSWER_ONLY\n",
	}} {
		var b bytes.Buffer
		if err := kamailiocfg.WriteVariant(&b, tc.v); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if b.String() != tc.want {
			t.Errorf("%s: got\n%s\nwant\n%s", tc.name, b.String(), tc.want)
		}
	}
}

func TestWriteVariantRefuses(t *testing.T) {
	// Each would change the cfg's syntax or split into two flags.
	// A call without the relay has no flags or answer to change.
	for name, v := range map[string]kamailiocfg.Variant{
		"no relay and answer only":   {NoRelay: true, AnswerOnly: true},
		"no relay with flags":        {NoRelay: true, OfferFlags: []string{kamailiocfg.EchoBackwards}},
		"no relay with answer flags": {NoRelay: true, AnswerFlags: []string{"strict-source"}},
	} {
		var b bytes.Buffer
		if err := kamailiocfg.WriteVariant(&b, v); err == nil {
			t.Errorf("%s accepted; wrote\n%s", name, b.String())
		}
	}
	for _, flag := range []string{"", "a b", `a"b`, "a\nb", "-x", "a\\b"} {
		for _, v := range []kamailiocfg.Variant{{OfferFlags: []string{flag}}, {AnswerFlags: []string{flag}}} {
			var b bytes.Buffer
			if err := kamailiocfg.WriteVariant(&b, v); err == nil {
				t.Errorf("flag %q in %+v accepted; wrote\n%s", flag, v, b.String())
			}
		}
	}
}
