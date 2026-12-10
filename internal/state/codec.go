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

package state

import (
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"unicode/utf8"

	kjson "sigs.k8s.io/json"

	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// payloadV1 is the payload version of every kind in schema 1.
const payloadV1 = 1

// sealJSON encodes v, one of this package's payload types, as the value of
// kind at key in the buckets of path.
func sealJSON(path [][]byte, key []byte, kind Kind, v any) ([]byte, error) {
	b, err := encodeJSON(v)
	if err != nil {
		return nil, err
	}
	return Seal(path, key, Header{kind, payloadV1, JSON}, b), nil
}

// fieldChecker is a payload type's own field rules, read step 6.
type fieldChecker interface{ checkFields() error }

// openJSON opens the value at key in the buckets of path as kind and
// decodes it into v. A payload that does not decode is unreadable; a
// block whose def does not give its key is corrupt.
func openJSON(path [][]byte, key, value []byte, kind Kind, v any) error {
	bad := func(verdict Verdict, err error) error {
		return &ValueError{verdict, append(path[:len(path):len(path)], key), err.Error()}
	}
	h, payload, err := Open(path, key, value)
	switch {
	case err != nil:
		return err
	case h.Kind != kind:
		return bad(Unreadable, fmt.Errorf("kind %#x, want %#x", h.Kind, kind))
	}
	if err := decodeJSON(payload, v); err != nil {
		return bad(Unreadable, err)
	}
	if c, ok := v.(fieldChecker); ok {
		if err := c.checkFields(); err != nil {
			return bad(Unreadable, err)
		}
	}
	if b, ok := v.(*BlockRecord); ok {
		if name := endpoint.NameOf(b.def()); name != string(key) {
			return bad(Corrupt, fmt.Errorf("def names %s", name))
		}
	}
	return nil
}

// encodeJSON marshals v with every nil slice and map made empty, since the
// decoder refuses null. v itself is not changed.
func encodeJSON(v any) ([]byte, error) {
	return json.Marshal(filled(reflect.ValueOf(v)).Interface())
}

func filled(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := range v.Len() {
			s.Index(i).Set(filled(v.Index(i)))
		}
		return s
	case reflect.Map:
		m := reflect.MakeMapWithSize(v.Type(), v.Len())
		for it := v.MapRange(); it.Next(); {
			m.SetMapIndex(it.Key(), filled(it.Value()))
		}
		return m
	case reflect.Struct:
		s := reflect.New(v.Type()).Elem()
		for i := range v.NumField() {
			s.Field(i).Set(filled(v.Field(i)))
		}
		return s
	case reflect.Pointer:
		return filled(v.Elem())
	}
	return v
}

// decodeJSON reads payload into v, a pointer, by the format's read steps:
// valid UTF-8 with paired surrogate escapes, one object and nothing
// around it, a strict decode, and every field present and not null.
func decodeJSON(payload []byte, v any) error {
	if !utf8.Valid(payload) {
		return errors.New("payload is not UTF-8")
	}
	if err := pairedSurrogates(payload); err != nil {
		return err
	}
	if len(payload) < 2 || payload[0] != '{' || payload[len(payload)-1] != '}' {
		return errors.New("payload is not one JSON object alone")
	}
	strict, err := kjson.UnmarshalStrict(payload, v)
	if err != nil {
		return err
	}
	if len(strict) > 0 {
		return errors.Join(strict...)
	}
	if err := present(payload, reflect.TypeOf(v).Elem()); err != nil {
		return err
	}
	return checkStrings(reflect.ValueOf(v).Elem(), 16<<10)
}

// pairedSurrogates checks that every \uD800 to \uDBFF escape is followed
// by a \uDC00 to \uDFFF one, and that no low one stands alone: the decoder
// turns a lone one into U+FFFD without an error. In valid JSON every
// backslash starts an escape.
func pairedSurrogates(p []byte) error {
	esc := func(i int) (uint64, bool) {
		if i+6 > len(p) || p[i] != '\\' || p[i+1] != 'u' {
			return 0, false
		}
		r, err := strconv.ParseUint(string(p[i+2:i+6]), 16, 16)
		return r, err == nil
	}
	for i := 0; i < len(p); i++ {
		if p[i] != '\\' {
			continue
		}
		r, ok := esc(i)
		switch {
		case !ok:
			i++
		case r >= 0xDC00 && r <= 0xDFFF:
			return fmt.Errorf("lone low surrogate escape at %d", i)
		case r >= 0xD800 && r <= 0xDBFF:
			if lo, ok := esc(i + 6); !ok || lo < 0xDC00 || lo > 0xDFFF {
				return fmt.Errorf("lone high surrogate escape at %d", i)
			}
			i += 11
		default:
			i += 5
		}
	}
	return nil
}

var textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()

// present checks that raw has every field of t, at every depth, but a
// field tagged added, and that none is null; the decoder takes a missing
// field or null as the zero value.
func present(raw []byte, t reflect.Type) error {
	if string(raw) == "null" {
		return errors.New("null")
	}
	if reflect.PointerTo(t).Implements(textUnmarshaler) {
		return nil
	}
	switch t.Kind() {
	case reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return integer(raw, true)
	case reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return integer(raw, false)
	case reflect.Int, reflect.Uint, reflect.Uintptr, reflect.Float32, reflect.Float64:
		return fmt.Errorf("%v is not a fixed-width integer", t)
	case reflect.Struct:
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return err
		}
		for i := range t.NumField() {
			name := t.Field(i).Tag.Get("json")
			f, ok := fields[name]
			if !ok && t.Field(i).Tag.Get("added") != "" {
				continue
			}
			if !ok {
				return fmt.Errorf("no field %q", name)
			}
			if err := present(f, t.Field(i).Type); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
	case reflect.Slice, reflect.Array:
		var elems []json.RawMessage
		if err := json.Unmarshal(raw, &elems); err != nil {
			return err
		}
		if t.Kind() == reflect.Array && len(elems) != t.Len() {
			return fmt.Errorf("%d elements for %v", len(elems), t)
		}
		for i, e := range elems {
			if err := present(e, t.Elem()); err != nil {
				return fmt.Errorf("[%d]: %w", i, err)
			}
		}
	case reflect.Map:
		var elems map[string]json.RawMessage
		if err := json.Unmarshal(raw, &elems); err != nil {
			return err
		}
		for k, e := range elems {
			if err := present(e, t.Elem()); err != nil {
				return fmt.Errorf("[%q]: %w", k, err)
			}
		}
	}
	return nil
}

// integer checks a number's spelling: decimal digits with no leading zero,
// and a minus sign only on a nonzero signed value. The decoder takes -0.
func integer(raw []byte, signed bool) error {
	digits := raw
	if signed && len(raw) > 1 && raw[0] == '-' && raw[1] != '0' {
		digits = raw[1:]
	}
	for i, c := range digits {
		if c < '0' || c > '9' || c == '0' && i == 0 && len(digits) > 1 {
			return fmt.Errorf("number %s", raw)
		}
	}
	if len(digits) == 0 {
		return errors.New("empty number")
	}
	return nil
}

// checkStrings applies read step 6 to every string in v, map keys too: at
// most max bytes, from the field's max tag, and no U+FFFD or C0 control.
// Read step 1 already found the payload to be valid UTF-8.
func checkStrings(v reflect.Value, max int) error {
	switch v.Kind() {
	case reflect.String:
		s := v.String()
		if len(s) > max {
			return fmt.Errorf("%d-byte string over %d", len(s), max)
		}
		for _, r := range s {
			if r < 0x20 || r == utf8.RuneError {
				return fmt.Errorf("string holds %U", r)
			}
		}
	case reflect.Struct:
		for i := range v.NumField() {
			f := v.Type().Field(i)
			limit, err := strconv.Atoi(f.Tag.Get("max"))
			if err != nil {
				limit = 16 << 10
			}
			if err := checkStrings(v.Field(i), limit); err != nil {
				return fmt.Errorf("%s: %w", f.Tag.Get("json"), err)
			}
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if err := checkStrings(v.Index(i), max); err != nil {
				return err
			}
		}
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			if err := checkStrings(it.Key(), max); err != nil {
				return err
			}
			if err := checkStrings(it.Value(), max); err != nil {
				return err
			}
		}
	}
	return nil
}
