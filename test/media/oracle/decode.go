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
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
)

// Decode reads one oracle-v1.json. It rejects unknown, missing, repeated
// and null keys; keys are checked in the raw JSON, since a missing key and
// a zero value decode alike.
func Decode(r io.Reader) (Params, error) {
	dec := json.NewDecoder(r)
	var data json.RawMessage
	if err := dec.Decode(&data); err != nil {
		return Params{}, fmt.Errorf("oracle: %w", err)
	}
	if dec.Decode(new(json.RawMessage)) != io.EOF {
		return Params{}, errors.New("oracle: data after the object")
	}
	var errs []error
	checkKeys("", reflect.TypeFor[Params](), data, &errs)
	if len(errs) > 0 {
		return Params{}, fmt.Errorf("oracle: %w", errors.Join(errs...))
	}
	var p Params
	if err := json.Unmarshal(data, &p); err != nil {
		return Params{}, fmt.Errorf("oracle: %w", err)
	}
	if p.Version != Version {
		return Params{}, fmt.Errorf("oracle: version %d, want %d", p.Version, Version)
	}
	if err := checkBatches(p.Batches); err != nil {
		return Params{}, fmt.Errorf("oracle: %w", err)
	}
	return p, nil
}

// Load decodes the file at path and returns its SHA-256 in lowercase hex.
func Load(path string) (Params, string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Params{}, "", err
	}
	p, err := Decode(bytes.NewReader(b))
	if err != nil {
		return Params{}, "", fmt.Errorf("%s: %w", path, err)
	}
	sum := sha256.Sum256(b)
	return p, hex.EncodeToString(sum[:]), nil
}

// checkKeys reports keys of data, the JSON of a t, that are missing,
// unknown or repeated, and nulls where t is not a pointer.
func checkKeys(path string, t reflect.Type, data json.RawMessage, errs *[]error) {
	if string(data) == "null" {
		if t.Kind() != reflect.Pointer {
			*errs = append(*errs, fmt.Errorf("%s: must not be null", path))
		}
		return
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array:
		var elems []json.RawMessage
		if json.Unmarshal(data, &elems) != nil {
			return // the decoder reports the type
		}
		if t.Kind() == reflect.Array && len(elems) != t.Len() {
			*errs = append(*errs, fmt.Errorf("%s: %d elements, want %d", path, len(elems), t.Len()))
		}
		for i, e := range elems {
			checkKeys(fmt.Sprintf("%s[%d]", path, i), t.Elem(), e, errs)
		}
	case reflect.Struct:
		m := members(path, data, errs)
		known := map[string]bool{}
		for f := range t.Fields() {
			name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
			known[name] = true
			v, ok := m[name]
			switch {
			case ok && opts == "omitempty" && empty(v):
				// An optional key is given a value or left out.
				*errs = append(*errs, fmt.Errorf("%s: empty, leave it out instead", join(path, name)))
			case ok:
				checkKeys(join(path, name), f.Type, v, errs)
			case opts != "omitempty":
				*errs = append(*errs, fmt.Errorf("%s: missing", join(path, name)))
			}
		}
		for _, k := range slices.Sorted(maps.Keys(m)) {
			if !known[k] {
				// The decoder matches keys case-insensitively.
				*errs = append(*errs, fmt.Errorf("%s: unknown field", join(path, k)))
			}
		}
	case reflect.Map:
		m := members(path, data, errs)
		for _, k := range slices.Sorted(maps.Keys(m)) {
			checkKeys(join(path, k), t.Elem(), m[k], errs)
		}
	}
}

// empty reports whether v is null or an empty array, object or string.
func empty(v json.RawMessage) bool {
	var x any
	if json.Unmarshal(v, &x) != nil {
		return false
	}
	switch x := x.(type) {
	case nil:
		return true
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	case string:
		return x == ""
	}
	return false
}

func join(path, name string) string { return strings.TrimPrefix(path+"."+name, ".") }

// members returns the members of the object in data and reports repeated
// keys, which readers in other languages may resolve differently.
func members(path string, data json.RawMessage, errs *[]error) map[string]json.RawMessage {
	m := map[string]json.RawMessage{}
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, _ := dec.Token(); tok != json.Delim('{') {
		return m // the decoder reports the type
	}
	for dec.More() {
		tok, _ := dec.Token()
		k, _ := tok.(string)
		var v json.RawMessage
		_ = dec.Decode(&v) // data is valid JSON
		if _, ok := m[k]; ok {
			*errs = append(*errs, fmt.Errorf("%s: appears twice", join(path, k)))
		}
		m[k] = v
	}
	return m
}
