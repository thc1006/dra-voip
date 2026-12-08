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
	"bytes"
	"reflect"
	"strings"
	"testing"
)

type sampleInner struct {
	L []uint16 `json:"l"`
	B bool     `json:"b"`
}

type sample struct {
	S  string            `json:"s" max:"16"`
	N  uint64            `json:"n"`
	I  int64             `json:"i"`
	L  []string          `json:"l" max:"16"`
	M  map[string]uint32 `json:"m" max:"16"`
	In []sampleInner     `json:"in"`
}

// checkPayloadType walks a payload type: exported fields only, no
// omitempty, no pointers or interfaces, nothing from k8s.io, fixed-width
// integers, and a max tag wherever a string is.
func checkPayloadType(t *testing.T, typ reflect.Type) {
	t.Helper()
	if strings.HasPrefix(typ.PkgPath(), "k8s.io/") {
		t.Errorf("%v is a k8s.io type", typ)
	}
	switch typ.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Func, reflect.Chan,
		reflect.Int, reflect.Uint, reflect.Uintptr, reflect.Float32, reflect.Float64:
		t.Errorf("%v in a payload", typ)
	case reflect.Slice, reflect.Array:
		checkPayloadType(t, typ.Elem())
	case reflect.Map:
		checkPayloadType(t, typ.Key())
		checkPayloadType(t, typ.Elem())
	case reflect.Struct:
		for i := range typ.NumField() {
			f := typ.Field(i)
			if !f.IsExported() || f.Anonymous || strings.Contains(f.Tag.Get("json"), ",") {
				t.Errorf("%v.%s: tag %q", typ, f.Name, f.Tag.Get("json"))
			}
			if strings.Contains(f.Type.String(), "string") && f.Tag.Get("max") == "" {
				t.Errorf("%v.%s: a string with no max tag", typ, f.Name)
			}
			checkPayloadType(t, f.Type)
		}
	}
}

// checkZeroRoundTrip encodes the zero value of a payload type, in which
// every slice and map is nil, and decodes it strictly.
func checkZeroRoundTrip(t *testing.T, zero any) {
	t.Helper()
	checkPayloadType(t, reflect.TypeOf(zero))
	b, err := encodeJSON(zero)
	if err != nil {
		t.Fatal(err)
	}
	if err := decodeJSON(b, reflect.New(reflect.TypeOf(zero)).Interface()); err != nil {
		t.Errorf("%T: %s does not decode: %v", zero, b, err)
	}
}

func TestEncodeFillsNil(t *testing.T) {
	v := sample{In: []sampleInner{{}}}
	b, err := encodeJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"s":"","n":0,"i":0,"l":[],"m":{},"in":[{"l":[],"b":false}]}`
	if string(b) != want {
		t.Errorf("encodeJSON = %s, want %s", b, want)
	}
	if v.L != nil || v.In[0].L != nil {
		t.Error("encodeJSON changed its argument")
	}
	checkZeroRoundTrip(t, sample{})
}

func TestDecodeSteps(t *testing.T) {
	ok := `{"s":"x","n":1,"i":-1,"l":["a"],"m":{"k":2},"in":[{"l":[3],"b":true}]}`
	with := func(old, new string) string { return strings.Replace(ok, old, new, 1) }
	for _, tc := range []struct {
		name, payload string
		ok            bool
	}{
		{"valid", ok, true},
		{"pair", with(`"x"`, `"😀"`), true},
		{"escaped backslash", with(`"x"`, `"\\ud800"`), true},
		{"not UTF-8", with(`"x"`, "\"\xff\""), false},
		{"lone high", with(`"x"`, `"\ud800"`), false},
		{"lone low", with(`"x"`, `"\udc00"`), false},
		{"reversed pair", with(`"x"`, `"\udc00\ud800"`), false},
		{"high then text", with(`"x"`, `"\ud800a"`), false},
		{"leading space", " " + ok, false},
		{"trailing space", ok + " ", false},
		{"trailing garbage", ok + "{}", false},
		{"array", "[" + ok + "]", false},
		{"unknown field", with(`"s":"x"`, `"s":"x","t":1`), false},
		{"duplicate", with(`"s":"x"`, `"s":"x","s":"y"`), false},
		{"escaped duplicate", with(`"s":"x"`, `"s":"x","\u0073":"y"`), false},
		{"case", with(`"s":"x"`, `"S":"x"`), false},
		{"missing", with(`"s":"x",`, ``), false},
		{"null", with(`"x"`, `null`), false},
		{"null list", with(`["a"]`, `null`), false},
		{"nested missing", with(`"l":[3],`, ``), false},
		{"nested null", with(`[3]`, `null`), false},
		{"nested duplicate", with(`"b":true`, `"b":true,"b":false`), false},
	} {
		var v sample
		if err := decodeJSON([]byte(tc.payload), &v); tc.ok != (err == nil) {
			t.Errorf("%s: %s: %v", tc.name, tc.payload, err)
		}
	}
}

// A lone surrogate escape under a good crc32c is unreadable, not usable.
func TestOpenJSONLoneSurrogate(t *testing.T) {
	payload := []byte(`{"s":"\ud800","n":0,"i":0,"l":[],"m":{},"in":[]}`)
	v := Seal(testPath, testKey, Header{KindBlock, 1, JSON}, payload)
	var got sample
	if err := openJSON(testPath, testKey, v, KindBlock, &got); verdict(err) != Unreadable {
		t.Errorf("openJSON = %v, want unreadable", err)
	}
	good, err := sealJSON(testPath, testKey, KindBlock, sample{S: "é"})
	if err != nil {
		t.Fatal(err)
	}
	if err := openJSON(testPath, testKey, good, KindBlock, &got); err != nil || got.S != "é" {
		t.Errorf("openJSON = %+v, %v", got, err)
	}
	if err := openJSON(testPath, testKey, good, KindIntent, &got); verdict(err) != Unreadable {
		t.Errorf("openJSON of a block as an intent = %v, want unreadable", err)
	}
	if !bytes.Contains(good, []byte(`"é"`)) {
		t.Errorf("sealJSON = %q", good)
	}
}
