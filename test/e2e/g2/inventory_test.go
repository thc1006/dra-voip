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

package g2

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// block is a block whose values a seed may draw: set, gate port and the
// first of its 64 media ports.
func block(name string, set int32, gate, media int64) v1alpha1.BlockEntry {
	return v1alpha1.BlockEntry{Name: name, KamailioSetID: set, MediaFirst: media, MediaLast: media + 63,
		GateIngress: v1alpha1.ListenerSpec{Port: int32(gate)}, RelayBackend: v1alpha1.ListenerSpec{Port: int32(gate + 10000)}}
}

func TestDrawn(t *testing.T) {
	eo := func(blocks ...v1alpha1.BlockEntry) v1alpha1.EndpointOwnership {
		return v1alpha1.EndpointOwnership{ObjectMeta: metav1.ObjectMeta{Name: "eo"}, Spec: v1alpha1.EndpointOwnershipSpec{Blocks: blocks}}
	}
	drawn := eo(block("b0", 1000, 16400, 1024), block("b1", 1101, 16401, 1088))
	backend := block("b1", 1101, 16401, 1088)
	backend.RelayBackend.Port = 26001
	for _, tc := range []struct {
		name string
		eos  []v1alpha1.EndpointOwnership
		want string // in the error; "" for none
	}{
		{name: "drawn", eos: []v1alpha1.EndpointOwnership{drawn, drawn}},
		{name: "none", want: "no EndpointOwnership"},
		{name: "one block", eos: []v1alpha1.EndpointOwnership{drawn, eo(block("b0", 1000, 16400, 1024))}, want: "eo has 1 blocks"},
		{name: "set 1", eos: []v1alpha1.EndpointOwnership{eo(block("b0", 1000, 16400, 1024), block("b1", 1, 16401, 1088))}, want: "block b1 has set 1,"},
		{name: "gate port", eos: []v1alpha1.EndpointOwnership{eo(block("b0", 1000, 25001, 1024), block("b1", 1101, 16401, 1088))}, want: "block b0 has set 1000, gate port 25001,"},
		{name: "backend port", eos: []v1alpha1.EndpointOwnership{eo(block("b0", 1000, 16400, 1024), backend)}, want: "backend port 26001"},
		{name: "media below", eos: []v1alpha1.EndpointOwnership{eo(block("b0", 1000, 16400, 19950), block("b1", 1101, 16401, 1088))}, want: "media ports 19950 to 20013"},
		{name: "media above", eos: []v1alpha1.EndpointOwnership{eo(block("b0", 1000, 16400, 20250), block("b1", 1101, 16401, 1088))}, want: "media ports 20250 to 20313"},
		{name: "media ending at 20000", eos: []v1alpha1.EndpointOwnership{eo(block("b0", 1000, 16400, 19937), block("b1", 1101, 16401, 1088))}, want: "media ports 19937 to 20000"},
		{name: "media starting at 20255", eos: []v1alpha1.EndpointOwnership{eo(block("b0", 1000, 16400, 20255), block("b1", 1101, 16401, 1088))}, want: "media ports 20255 to 20318"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Drawn(tc.eos)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Drawn() = %v, want %q", err, tc.want)
			}
		})
	}
}
