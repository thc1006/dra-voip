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

// openJSON opens the value at key in the buckets of path as kind and
// decodes it into v. A payload that does not decode is unreadable.
func openJSON(path [][]byte, key, value []byte, kind Kind, v any) error {
	h, payload, err := Open(path, key, value)
	if err == nil && h.Kind != kind {
		err = &ValueError{Unreadable, append(path[:len(path):len(path)], key), fmt.Sprintf("kind %#x, want %#x", h.Kind, kind)}
	}
	if err != nil {
		return err
	}
	if err := decodeJSON(payload, v); err != nil {
		return &ValueError{Unreadable, append(path[:len(path):len(path)], key), err.Error()}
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
	return present(payload, reflect.TypeOf(v).Elem())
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

// present checks that raw has every field of t, at every depth, and that
// none is null; the decoder takes a missing field or null as the zero
// value.
func present(raw []byte, t reflect.Type) error {
	if string(raw) == "null" {
		return errors.New("null")
	}
	if reflect.PointerTo(t).Implements(textUnmarshaler) {
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return err
		}
		for i := range t.NumField() {
			name := t.Field(i).Tag.Get("json")
			f, ok := fields[name]
			if !ok {
				return fmt.Errorf("no field %q", name)
			}
			if err := present(f, t.Field(i).Type); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
	case reflect.Slice:
		var elems []json.RawMessage
		if err := json.Unmarshal(raw, &elems); err != nil {
			return err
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
