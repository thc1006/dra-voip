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

package kamailiocfg

import (
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/topology"
)

// RTPengine offer flags of the self-tests (mr26.0.1.30
// docs/ng_control_protocol.md; a hyphen may stand for a space, L975).
const (
	// EchoBackwards sends the caller's media back to the caller and drops
	// the callee's (L518 to L522): self-test 3.
	EchoBackwards = "media-echo=backwards"
	// ForceTranscoding transcodes even PCMU to PCMU (L1020 to L1024):
	// self-test 5.
	ForceTranscoding = "force-transcoding"
	// Recrypt checks and encrypts all SRTP again (L1250 to L1266): F05.
	Recrypt = "recrypt"
)

// flag keeps a flag one word of the define's string.
var flag = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9=._-]*$`)

// Variant is how the Kamailio config of a G0 call differs from M01's.
type Variant struct {
	// SameRelay puts every caller in relay-1's set, so that both calls of
	// the crosstalk variant share one relay.
	SameRelay bool
	// OfferFlags are added to M01's for rtpengine_offer.
	OfferFlags []string
	// AnswerFlags are added to M01's for rtpengine_answer.
	AnswerFlags []string
	// NoRelay calls no rtpengine function, so the media goes from UA to
	// UA: self-test 1.
	NoRelay bool
	// AnswerOnly has rtpengine write its SDP to a variable and leave the
	// body, and puts only the answer back: self-test 2.
	AnswerOnly bool
}

// Topology returns t with the relay sets of the variant.
func (v Variant) Topology(t topology.Topology) topology.Topology {
	t.Sets = maps.Clone(t.Sets)
	if v.SameRelay && len(t.Relays) > 0 {
		for user := range t.Sets {
			t.Sets[user] = t.Relays[0].SetID
		}
	}
	return t
}

// WriteVariant writes g0-variant.cfg, which g0.cfg includes first: the
// defines that set the variant's rtpengine flags.
func WriteVariant(w io.Writer, v Variant) error {
	if v.NoRelay && (v.AnswerOnly || len(v.OfferFlags)+len(v.AnswerFlags) > 0) {
		return fmt.Errorf("a variant without the relay has no flags or answer to change: %+v", v)
	}
	offer := append([]string{"replace-origin"}, v.OfferFlags...)
	answer := append([]string{"replace-origin"}, v.AnswerFlags...)
	for _, f := range append(slices.Clone(v.OfferFlags), v.AnswerFlags...) {
		if !flag.MatchString(f) {
			return fmt.Errorf("flag %q is not allowed in the cfg", f)
		}
	}
	var b strings.Builder
	b.WriteString("# Generated for the call's variant; do not edit.\n")
	fmt.Fprintf(&b, "#!define G0_OFFER_FLAGS \"%s\"\n", strings.Join(offer, " "))
	fmt.Fprintf(&b, "#!define G0_ANSWER_FLAGS \"%s\"\n", strings.Join(answer, " "))
	if v.NoRelay {
		b.WriteString("#!define G0_NO_RELAY\n")
	}
	if v.AnswerOnly {
		b.WriteString("#!define G0_ANSWER_ONLY\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}
