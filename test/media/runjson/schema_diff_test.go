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
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// mutate calls f with the path of each value in v and a function that
// replaces it, depth first.
func mutate(v any, path string, f func(path string, v any, set func(any))) {
	switch x := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(x)) {
			f(path+"/"+k, x[k], func(n any) { x[k] = n })
			mutate(x[k], path+"/"+k, f)
		}
	case []any:
		for i := range x {
			f(fmt.Sprintf("%s/%d", path, i), x[i], func(n any) { x[i] = n })
			mutate(x[i], fmt.Sprintf("%s/%d", path, i), f)
		}
	}
}

// elements matches the array indexes in a path.
var elements = regexp.MustCompile(`/[0-9]+`)

// variants returns the values that replace v, by name.
func variants(v any) map[string]any {
	m := map[string]any{"null": nil}
	switch x := v.(type) {
	case string:
		m["empty"], m["upper"], m["number"] = "", strings.ToUpper(x), json.Number("1")
		m["+LF"], m["+CR"], m["+U+2028"] = x+"\n", x+"\r", x+" "
		m["NBSP+"], m["VT+"] = " "+x, "\v"+x
	case json.Number:
		if !strings.ContainsAny(string(x), ".eE") {
			m["1.0"] = json.Number(string(x) + ".0")
		}
		m["1e400"] = json.Number("1e400")
		m["-1"], m["1.5"], m["string"] = json.Number("-1"), json.Number("1.5"), string(x)
	case bool:
		m["number"] = json.Number("0")
	case map[string]any:
		m["array"] = []any{}
		if len(x) > 0 {
			k := slices.Sorted(maps.Keys(x))[0]
			m["unknown key"] = maps.Clone(x)
			m["unknown key"].(map[string]any)["zz"] = 1.0
			m["capitalized key"] = maps.Clone(x)
			delete(m["capitalized key"].(map[string]any), k)
			m["capitalized key"].(map[string]any)[strings.ToUpper(k[:1])+k[1:]] = x[k]
		}
	case []any:
		m["object"] = map[string]any{}
	}
	return m
}

// shapeErr returns the error of Decode before Validate: strict decoding
// and the check of the keys.
func shapeErr(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var r Run
	if err := dec.Decode(&r); err != nil {
		return err
	}
	var errs []error
	checkKeys("", reflect.TypeFor[Run](), readValue(data), &errs)
	return errors.Join(errs...)
}

// TestSchemaAgreesWithDecode changes each value of each fixture in turn and
// compares the schema with Decode. The schema checks less than Validate, so
// Decode must refuse all the schema refuses. What Decode refuses before
// Validate, the shape of the JSON, the schema must refuse too, except a
// number Go cannot read into its field: an integer written as 1.0 and a
// number beyond the range of the field.
func TestSchemaAgreesWithDecode(t *testing.T) {
	type change struct {
		where, name string
		data        []byte
	}
	var changes []change
	seen := map[string]bool{}
	for _, path := range fixtures(t) {
		dec := json.NewDecoder(bytes.NewReader(readFile(t, path)))
		dec.UseNumber()
		var root any
		if err := dec.Decode(&root); err != nil {
			t.Fatal(err)
		}
		mutate(root, "", func(at string, v any, set func(any)) {
			// Fixtures share most paths, and one element of an array
			// stands for all.
			if dup(seen, elements.ReplaceAllString(at, "/0")) {
				return
			}
			vs := variants(v)
			for _, name := range slices.Sorted(maps.Keys(vs)) {
				set(vs[name])
				data, err := json.Marshal(root)
				set(v)
				if err != nil {
					t.Fatal(err)
				}
				changes = append(changes, change{filepath.Base(path) + " " + at, name, data})
			}
		})
	}
	if len(changes) < 2000 {
		t.Errorf("made %d changes", len(changes))
	}
	sch := compileSchema(t)
	var wg sync.WaitGroup
	next := make(chan change)
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for c := range next {
				inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(c.data))
				if err != nil {
					t.Error(err)
					continue
				}
				if err := sch.Validate(inst); err != nil {
					if _, derr := Decode(bytes.NewReader(c.data)); derr == nil {
						t.Errorf("%s %s: Decode takes what the schema refuses: %v", c.where, c.name, err)
					}
				} else if err := shapeErr(c.data); err != nil && c.name != "1.0" && c.name != "1e400" {
					t.Errorf("%s %s: the schema takes a shape Decode refuses: %v", c.where, c.name, err)
				}
			}
		})
	}
	for _, c := range changes {
		next <- c
	}
	close(next)
	wg.Wait()
}
