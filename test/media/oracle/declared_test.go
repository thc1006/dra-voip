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

package oracle

import (
	"strings"
	"testing"
)

func TestCheckDeclared(t *testing.T) {
	checkCase(t, "spill", "grid.spillMs 1, want 85", func(p *Params) { p.Grid.SpillMs = 1 })
	checkCase(t, "anchor prior", "limits.anchorPriorMs 5000, want 300", func(p *Params) { p.Limits.AnchorPriorMs = 5000 })
	checkCase(t, "assumptions", "assumptions: none", func(p *Params) { p.Assumptions = nil })
	checkCase(t, "delay prior", "batch g0a-podman: dDirPriorMs 40, want 20", func(p *Params) {
		p.Batches[0].DDirPriorMs, p.Batches[0].Derivation.DDirPriorMs = 40, 40
	})
	checkCase(t, "p 1", "", func(p *Params) { p.Batches[0].P = 1 })
	checkCase(t, "p 1.5", "p 1.5 or q 0.03 is not a fraction", func(p *Params) { p.Batches[0].P = 1.5 })
	checkCase(t, "q 0", "", func(p *Params) { p.Batches[1].Q = 0 })
	checkCase(t, "q -0.5", "p 0.97 or q -0.5 is not a fraction", func(p *Params) { p.Batches[1].Q = -0.5 })
}

func TestCheckRevision(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	checkCase(t, "revision 2", "", func(p *Params) { p.Revision, p.PreviousSHA256 = 2, sum })
	checkCase(t, "revision 2 without previous", `previousSHA256 "" is not a sha256`, func(p *Params) { p.Revision = 2 })
	checkCase(t, "upper case", "is not a sha256 in lowercase hex", func(p *Params) { p.Revision, p.PreviousSHA256 = 2, strings.ToUpper(sum) })
	checkCase(t, "revision 1 with previous", "previousSHA256", func(p *Params) { p.PreviousSHA256 = sum })
	checkCase(t, "revision 0", "revision 0 is under 1", func(p *Params) { p.Revision = 0 })
	checkCase(t, "nothing changed", "changed: none", func(p *Params) { p.Changed = nil })
	checkCase(t, "unknown batch", `changed[1] "g0a-docker" is not top-level or a batch`, func(p *Params) { p.Changed = []string{"top-level", "g0a-docker"} })
	checkCase(t, "twice", `changed[1] "g0b"`, func(p *Params) { p.Changed = []string{"g0b", "g0b"} })
}

func TestCheckDirections(t *testing.T) {
	checkCase(t, "none", "batch g0b: dDirMs: no directions", func(p *Params) { p.Batches[1].DDirMs = nil })
	for _, d := range []string{"ua-a>relay-1>ua-b", "ua-a/relay-1", "ua-a//ua-b", "ua-a/relay-1/ua-a", "a/b/c/d"} {
		checkCase(t, d, `dDirMs "`+d+`" is not sender/relay/receiver`, func(p *Params) { p.Batches[0].DDirMs[d] = 1 })
	}
}
