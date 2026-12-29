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

package runjson

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"regexp/syntax"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func decodeSchema(t *testing.T) map[string]any {
	t.Helper()
	var s map[string]any
	if err := json.Unmarshal(Schema(), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSchemaIsJSON(t *testing.T) {
	s := decodeSchema(t)
	if s["$schema"] != "https://json-schema.org/draft/2020-12/schema" {
		t.Errorf("$schema = %v", s["$schema"])
	}
	name := fmt.Sprintf("run-v%d.schema.json", SchemaVersion)
	if id := "https://github.com/thc1006/dra-voip/test/media/runjson/" + name; s["$id"] != id {
		t.Errorf("$id = %v, want %s", s["$id"], id)
	}
	if !bytes.Equal(readFile(t, name), Schema()) {
		t.Errorf("Schema is not %s", name)
	}
}

// schemaSHA256 holds the SHA-256 of the schema of each version. Versions
// 1 to 10 are frozen: a change to the schema bumps SchemaVersion and adds a
// hash here.
var schemaSHA256 = map[int]string{
	1:  "d63625ed1f1dfc71f5dab4f98fa7e0abd054fcf5b0ef508b0bb1f0213dc59cf2",
	2:  "eae99652b761f9064b6705aedf39a7c93eff0e9a5d912ed23bedff521536ea37",
	3:  "914750d17a9cd1bf511b6bdb5f71aac705fad42c3793c6cd47dc5a032e4413e5",
	4:  "19c97edb74629c5e30e5d3d46622925b4828b62c24ed73f7b64f790ff7f10751",
	5:  "a227003405172891a471cd6fcabada054309cf5c637d9770a10507d8c1762e3f",
	6:  "2622aea9fee4a92548794967ccb95c4a758abe51932043f632a2a4fe520b00d0",
	7:  "18a1c8adc34050e486d08cd7122e56f9d7b8d0235c53d4080932e897e472c474",
	8:  "03bafce585a6c21906cecea9b14c109788feb91df46dac87345444fdeedcf5be",
	9:  "178bd778751a80cca18da488dfef0229d9af228aa6c52d9707e6f4eaee19380a",
	10: "050010cff855732027c371aaeed5b38df4abc4764667854dd2326a8085cc3c86",
}

func TestSchemaPinned(t *testing.T) {
	if got := fmt.Sprintf("%x", sha256.Sum256(Schema())); got != schemaSHA256[SchemaVersion] {
		t.Errorf("the schema of version %d has SHA-256 %s, not %s", SchemaVersion, got, schemaSHA256[SchemaVersion])
	}
}

// TestPatternsAreASCII keeps each pattern of the schema to ASCII classes
// and literals. Then it means the same in Go and in ECMA-262, whose \s, \S
// and . differ from Go's on CR, NBSP, U+2028 and other characters.
func TestPatternsAreASCII(t *testing.T) {
	var ascii func(re *syntax.Regexp) bool
	ascii = func(re *syntax.Regexp) bool {
		switch re.Op {
		case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
			return false
		case syntax.OpLiteral, syntax.OpCharClass:
			for _, r := range re.Rune {
				if r < ' ' || r > '~' {
					return false
				}
			}
		}
		return !slices.ContainsFunc(re.Sub, func(s *syntax.Regexp) bool { return !ascii(s) })
	}
	all := slices.Collect(maps.Values(formats))
	for _, re := range append(all, timePattern) {
		if p, err := syntax.Parse(re.String(), syntax.Perl); err != nil || !ascii(p) {
			t.Errorf("%s: not ASCII only (%v)", re, err)
		}
	}
}

// typeSchema returns the schema that t implies, adding the definitions of
// the named types it uses to defs.
func typeSchema(t reflect.Type, defs map[string]any) any {
	ref := map[string]any{"$ref": "#/$defs/" + t.Name()}
	switch {
	case t == reflect.TypeFor[time.Time]():
		defs["Time"] = map[string]any{"type": "string", "format": "date-time", "pattern": timePattern.String()}
		return ref
	case formats[t] != nil:
		defs[t.Name()] = map[string]any{"type": "string", "pattern": formats[t].String()}
		return ref
	case enums[t] != nil:
		var values []any
		for _, v := range enums[t] {
			values = append(values, v)
		}
		defs[t.Name()] = map[string]any{"enum": values}
		return ref
	}
	switch t.Kind() {
	case reflect.Pointer:
		return map[string]any{"anyOf": []any{typeSchema(t.Elem(), defs), map[string]any{"type": "null"}}}
	case reflect.Slice:
		return map[string]any{"type": "array", "items": typeSchema(t.Elem(), defs)}
	case reflect.Map:
		return map[string]any{"type": "object", "additionalProperties": typeSchema(t.Elem(), defs)}
	case reflect.Struct:
		defs[t.Name()] = objectSchema(t, defs)
		return ref
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int64:
		return map[string]any{"type": "integer"}
	case reflect.Uint32:
		return map[string]any{"type": "integer", "minimum": 0.0, "maximum": float64(math.MaxUint32)}
	case reflect.Uint64:
		return map[string]any{"type": "integer", "minimum": 0.0, "maximum": float64(maxSafeInteger)}
	case reflect.Float64:
		return map[string]any{"type": "number"}
	}
	return map[string]any{"type": t.Kind().String()}
}

// nonNegative are a capture's drop counts, which Validate refuses below 0.
var nonNegative = map[string]bool{"Capture.KernelDrops": true, "Capture.DroppedByInterface": true}

// objectSchema requires exactly the fields that are not omitempty or
// omitzero, which Decode requires too.
func objectSchema(t reflect.Type, defs map[string]any) map[string]any {
	props := map[string]any{}
	var required []any
	for f := range t.Fields() {
		name, optional := jsonField(f)
		props[name] = typeSchema(f.Type, defs)
		if nonNegative[t.Name()+"."+f.Name] {
			// Both are pointers: the integer is the first of anyOf.
			props[name].(map[string]any)["anyOf"].([]any)[0].(map[string]any)["minimum"] = 0.0
		}
		if !optional {
			required = append(required, name)
		}
	}
	s := map[string]any{"type": "object", "additionalProperties": false, "properties": props}
	if required != nil {
		s["required"] = required
	}
	return s
}

// diffSchema reports where got differs from want, ignoring descriptions.
func diffSchema(path string, want, got any) []string {
	w, wok := want.(map[string]any)
	g, gok := got.(map[string]any)
	if !wok || !gok {
		if !reflect.DeepEqual(want, got) {
			return []string{path + ": got " + toJSON(got) + ", want " + toJSON(want)}
		}
		return nil
	}
	keys := slices.Collect(maps.Keys(w))
	for k := range g {
		if _, ok := w[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	var diffs []string
	for _, k := range keys {
		// A property may be called description too.
		if k != "description" || strings.HasSuffix(path, "/properties") {
			diffs = append(diffs, diffSchema(path+"/"+k, w[k], g[k])...)
		}
	}
	return diffs
}

func toJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// schemaDiff compares the schema s with the one the types imply.
func schemaDiff(s map[string]any) []string {
	defs := map[string]any{}
	want := objectSchema(reflect.TypeFor[Run](), defs)
	want["properties"].(map[string]any)["schemaVersion"] = map[string]any{"const": float64(SchemaVersion)}
	want["$defs"] = defs
	for _, k := range []string{"$schema", "$id", "title"} {
		want[k] = s[k]
	}
	return diffSchema("", want, s)
}

func TestSchemaMatchesTypes(t *testing.T) {
	for _, d := range schemaDiff(decodeSchema(t)) {
		t.Error(d)
	}
}

func TestSchemaMismatchDetected(t *testing.T) {
	s := decodeSchema(t)
	delete(s["properties"].(map[string]any), "caseID")
	if d := schemaDiff(s); len(d) != 1 || !strings.Contains(d[0], "/properties/caseID") {
		t.Errorf("diffs = %q", d)
	}
}

// compileSchema compiles Schema, asserting formats.
func compileSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(Schema()))
	if err != nil {
		t.Fatal(err)
	}
	id := doc.(map[string]any)["$id"].(string)
	c := jsonschema.NewCompiler()
	c.AssertFormat() // or date-time is only an annotation
	if err := c.AddResource(id, doc); err != nil {
		t.Fatal(err)
	}
	sch, err := c.Compile(id)
	if err != nil {
		t.Fatal(err)
	}
	return sch
}

func TestFixturesMatchSchema(t *testing.T) {
	sch := compileSchema(t)
	validate := func(data []byte) error {
		v, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			return err
		}
		return sch.Validate(v)
	}
	for _, path := range fixtures(t) {
		if err := validate(readFile(t, path)); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
	// Each invalid input is a fixture changed in one place; the schema and
	// Decode must both refuse it, at that place. Known differences, which
	// only Decode refuses: an integer written as 1.0 or 1e0, a number beyond
	// the range of its Go type, a key that appears twice, and the time
	// 0001-01-01T00:00:00Z, the zero time.Time, which reads as not set.
	// Decode also refuses a string that ends in a newline after a match. So
	// does a pattern read as ECMA-262, which JSON Schema asks for, but a
	// validator whose $ also matches before a final newline, such as one
	// using Python's re, accepts it.
	for _, tc := range []struct{ name, fixture, old, new, schemaErr, decodeErr string }{
		{"no runID", "g0a-smoke", `  "runID": "20261204T143000Z-1a2b",` + "\n", "", "missing property 'runID'", "runID: missing"},
		{"bad start", "g0a-smoke", `"2026-12-04T14:30:00.123456789Z"`, `"2026/12/04 14:30:00"`, "at '/start'", "2026/12/04"},
		{"start +00:00", "g0a-smoke", `"2026-12-04T14:30:00.123456789Z"`, `"2026-12-04T14:30:00.123456789+00:00"`, "at '/start'", "start: "},
		{"leap second", "g0a-smoke", `"2026-12-04T14:30:00.123456789Z"`, `"2026-12-31T23:59:60Z"`, "at '/start'", "second out of range"},
		{"month 13", "g0a-smoke", `"2026-12-04T14:30:00.123456789Z"`, `"2026-13-04T14:30:00Z"`, "at '/start'", "month out of range"},
		// Only the date-time format, not the pattern, refuses February 30.
		{"February 30", "g0a-smoke", `"2026-12-04T14:30:00.123456789Z"`, `"2026-02-30T14:30:00Z"`, "at '/start'", "day out of range"},
		{"empty cause", "lab-formal", `"value": "PASS"`, `"value": "PASS", "cause": ""`, "at '/verdict/cause'", "verdict.cause: must not be an empty string"},
		{"seed -1", "g0a-baseline", `"value": 4242`, `"value": -1`, "at '/seed/value'", "seed.value"},
		{"seed 2^64", "g0a-baseline", `"value": 4242`, `"value": 18446744073709551616`, "at '/seed/value'", "seed.value"},
		{"null modparam", "g0a-baseline", `"modparams": {`, `"modparams": {"tm.fr_timer": null,`, "at '/kamailio/modparams/tm.fr_timer'", "kamailio.modparams.tm.fr_timer: must not be null"},
		{"ssrc 2^32", "g0a-baseline", `"ssrc": 305419896`, `"ssrc": 4294967296`, "at '/directions/0/otherSSRCs/0/ssrc'", "ssrc"},
		{"kernel drops -1", "g0a-smoke", `"kernelDrops": 0`, `"kernelDrops": -1`, "at '/captures/0/kernelDrops'", "captures[0].kernelDrops: is negative"},
		{"interface drops -1", "g0a-smoke", `"droppedByInterface": null`, `"droppedByInterface": -1`, "at '/captures/0/droppedByInterface'", "captures[0].droppedByInterface: is negative"},
		{"start time -1", "g0b-baseline", `"startTime": 982211`, `"startTime": -1`, "at '/injections/0/target/startTime'", "startTime"},
	} {
		data := readFile(t, "testdata/"+tc.fixture+".json")
		if !bytes.Contains(data, []byte(tc.old)) {
			t.Fatalf("%s: %q is not in %s", tc.name, tc.old, tc.fixture)
		}
		bad := bytes.Replace(data, []byte(tc.old), []byte(tc.new), 1)
		if err := validate(bad); err == nil || !strings.Contains(err.Error(), tc.schemaErr) {
			t.Errorf("%s: schema: %v", tc.name, err)
		}
		if _, err := Decode(bytes.NewReader(bad)); err == nil || !strings.Contains(err.Error(), tc.decodeErr) {
			t.Errorf("%s: Decode: %v", tc.name, err)
		}
	}
	zero := bytes.Replace(readFile(t, "testdata/g0a-smoke.json"), []byte("2026-12-04T14:30:00.123456789Z"), []byte("0001-01-01T00:00:00Z"), 1)
	if _, err := Decode(bytes.NewReader(zero)); validate(zero) != nil || err == nil || !strings.Contains(err.Error(), "start: is required") {
		t.Errorf("zero time: schema: %v, Decode: %v", validate(zero), err)
	}
}
