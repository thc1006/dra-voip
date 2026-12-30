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

package v1alpha1

import (
	"encoding/json"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
)

// eoBudget is the size budget of an EndpointOwnership's spec and status;
// eoWorstCase is the size the chosen limits give, to be changed with them.
const (
	eoBudget    = 512 << 10
	eoWorstCase = 458184
)

// plainText is the pattern of the CRDs' free-text strings: printable ASCII
// that JSON writes as itself, so a string's stored size is its length.
const plainText = `^[ !#-%'-;=?-\[\]-~]*$`

// plainPatterns are the string patterns that admit only characters JSON
// writes as themselves.
var plainPatterns = []string{
	plainText,
	`^[0-9a-f]{32}$`,
	`^ep-[0-9a-f]{24}$`,
	`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`,
}

func TestPlainTextPattern(t *testing.T) {
	re := regexp.MustCompile(plainText)
	n := 0
	for r := range rune(0x3000) {
		if s := string(r); re.MatchString(s) {
			n++
			if b, _ := json.Marshal(s); len(b) != 3 {
				t.Errorf("%U matches, JSON %s", r, b)
			}
		}
	}
	// Printable ASCII without the five characters JSON escapes.
	if n != 90 {
		t.Errorf("pattern admits %d characters, want 90", n)
	}
}

// worstCase returns the largest JSON value that s allows. A string of a
// pattern outside plainPatterns, or of none, is made of "<", which JSON
// writes in six bytes.
func worstCase(t *testing.T, path string, s *structuralschema.Structural) any {
	t.Helper()
	v := s.ValueValidation
	if v == nil {
		v = &structuralschema.ValueValidation{}
	}
	switch s.Type {
	case "object":
		m := map[string]any{}
		for k, p := range s.Properties {
			m[k] = worstCase(t, path+"."+k, &p)
		}
		return m
	case "array":
		if v.MaxItems == nil {
			t.Fatalf("%s: no maxItems", path)
		}
		l := make([]any, *v.MaxItems)
		for i := range l {
			l[i] = worstCase(t, path+"[]", s.Items)
		}
		return l
	case "string":
		longest := ""
		for _, e := range v.Enum {
			if s, ok := e.Object.(string); ok && len(s) > len(longest) {
				longest = s
			}
		}
		if longest != "" {
			return longest
		}
		if v.MaxLength == nil {
			t.Fatalf("%s: no maxLength", path)
		}
		c := "<"
		if v.Format == "date-time" || slices.Contains(plainPatterns, v.Pattern) {
			c = "a"
		}
		return strings.Repeat(c, int(*v.MaxLength))
	case "integer":
		lo, hi := float64(math.MinInt64), float64(math.MaxInt64)
		if v.Minimum != nil {
			lo = *v.Minimum
		}
		if v.Maximum != nil {
			hi = *v.Maximum
		}
		if len(strconv.FormatFloat(lo, 'f', 0, 64)) > len(strconv.FormatFloat(hi, 'f', 0, 64)) {
			return json.Number(strconv.FormatFloat(lo, 'f', 0, 64))
		}
		return json.Number(strconv.FormatFloat(hi, 'f', 0, 64))
	case "boolean":
		return false
	}
	t.Fatalf("%s: type %q", path, s.Type)
	return nil
}

// TestEOWorstCaseSize builds the largest spec and status the CRD accepts
// and checks that they fit the budget, so every record the CRD accepts can
// be stored, with room left for metadata under etcd's 1.5 MiB.
func TestEOWorstCaseSize(t *testing.T) {
	b, err := os.ReadFile(eoCRD)
	if err != nil {
		t.Fatal(err)
	}
	c, err := parseCRD(b)
	if err != nil {
		t.Fatal(err)
	}
	spec, status := c.s.Properties["spec"], c.s.Properties["status"]
	largest := worstCase(t, "spec", &spec).(map[string]any)
	// A rule limits the retiredClaimUIDs of all 64 owners to 4096.
	for _, o := range largest["owners"].([]any) {
		o := o.(map[string]any)
		o["retiredClaimUIDs"] = o["retiredClaimUIDs"].([]any)[:4096/64]
	}
	out, err := json.Marshal(map[string]any{"spec": largest, "status": worstCase(t, "status", &status)})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("largest spec and status: %d bytes, %.1f%% of %d", len(out), 100*float64(len(out))/eoBudget, eoBudget)
	if len(out) > eoBudget {
		t.Errorf("largest spec and status %d bytes, budget %d", len(out), eoBudget)
	}
	if len(out) != eoWorstCase {
		t.Errorf("largest spec and status %d bytes, want %d: a limit changed", len(out), eoWorstCase)
	}
}
