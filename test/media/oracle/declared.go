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
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Declared values the program is written for: the marker spill, the
// anchor gap prior and each batch's network delay prior. Another value
// changes these, with its approval.
const (
	SpillMs       = 85
	AnchorPriorMs = 300
)

// DDirPriorMs is the network delay prior of each batch.
var DDirPriorMs = map[string]float64{"g0a-podman": 20, "g0a-docker": 20, "g0b": 100}

// injectionWidthLimitMs are the batches that declare an injection width
// limit of their own, in place of limits.injectionWidthMs.
var injectionWidthLimitMs = map[string]float64{"g0a-podman": 8.5, "g0a-docker": 8.5, "g0b": 2}

var sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// checkDeclared returns the problems of p's declared values, revision
// record and direction names.
func (p Params) checkDeclared() []string {
	var out []string
	add := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	if p.Grid.SpillMs != SpillMs {
		add("grid.spillMs %d, want %d", p.Grid.SpillMs, SpillMs)
	}
	if p.Limits.AnchorPriorMs != AnchorPriorMs {
		add("limits.anchorPriorMs %g, want %d", p.Limits.AnchorPriorMs, AnchorPriorMs)
	}
	if len(p.Assumptions) == 0 {
		add("assumptions: none")
	}
	switch {
	case p.Revision < 1:
		add("revision %d is under 1", p.Revision)
	case p.Revision == 1 && p.PreviousSHA256 != "":
		add("previousSHA256 %q in revision 1", p.PreviousSHA256)
	case p.Revision > 1 && !sha256Pattern.MatchString(p.PreviousSHA256):
		add("previousSHA256 %q is not a sha256 in lowercase hex", p.PreviousSHA256)
	}
	if len(p.Changed) == 0 {
		add("changed: none")
	}
	for i, c := range p.Changed {
		known := c == "top-level" || slices.ContainsFunc(p.Batches, func(b Batch) bool { return b.Name == c })
		if !known || slices.Index(p.Changed, c) < i {
			add("changed[%d] %q is not top-level or a batch, or appears twice", i, c)
		}
	}
	for _, b := range p.Batches {
		if b.P > 1 || b.Q < 0 {
			add("batch %s: p %g or q %g is not a fraction", b.Name, b.P, b.Q)
		}
		if prior, ok := DDirPriorMs[b.Name]; ok && b.DDirPriorMs != prior {
			add("batch %s: dDirPriorMs %g, want %g", b.Name, b.DDirPriorMs, prior)
		}
		switch w, ok := injectionWidthLimitMs[b.Name]; {
		case ok && (b.InjectionWidthLimitMs == nil || *b.InjectionWidthLimitMs != w):
			add("batch %s: injectionWidthLimitMs is not the declared %g ms", b.Name, w)
		case !ok && b.InjectionWidthLimitMs != nil:
			add("batch %s: injectionWidthLimitMs is set, but the batch declares none", b.Name)
		}
		if len(b.DDirMs) == 0 {
			add("batch %s: dDirMs: no directions", b.Name)
		}
		for _, d := range slices.Sorted(maps.Keys(b.DDirMs)) {
			parts := strings.Split(d, "/")
			if len(parts) != 3 || slices.Contains(parts, "") || parts[0] == parts[2] {
				add("batch %s: dDirMs %q is not sender/relay/receiver", b.Name, d)
			}
		}
	}
	return out
}
