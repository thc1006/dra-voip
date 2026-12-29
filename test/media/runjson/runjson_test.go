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
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// fixtures returns the fixtures in testdata.
func fixtures(t *testing.T) []string {
	t.Helper()
	all, err := filepath.Glob("testdata/*.json")
	if err != nil || len(all) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	return all
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// fixture decodes testdata/NAME.json.
func fixture(t *testing.T, name string) Run {
	t.Helper()
	r, err := Decode(bytes.NewReader(readFile(t, "testdata/"+name+".json")))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRoundTripFixtures(t *testing.T) {
	for _, path := range fixtures(t) {
		data := readFile(t, path)
		r, err := Decode(bytes.NewReader(data))
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		var out bytes.Buffer
		if err := r.Encode(&out); err != nil {
			t.Errorf("%s: Encode: %v", path, err)
		} else if !bytes.Equal(out.Bytes(), data) {
			t.Errorf("%s: Encode wrote\n%s", path, out.Bytes())
		}
	}
}

func TestRejectUnknownField(t *testing.T) {
	data := readFile(t, "testdata/g0a-smoke.json")
	// The decoder alone would take "caseid" for caseID, and the last of two
	// caseID keys.
	for key, want := range map[string]string{"verdicts": "verdicts", "caseid": "caseid: unknown", "caseID": "caseID: appears twice"} {
		bad := bytes.Replace(data, []byte("{\n"), []byte(`{"`+key+`": "x",`), 1)
		if _, err := Decode(bytes.NewReader(bad)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v", key, err)
		}
	}
}

func TestRejectTimeFormats(t *testing.T) {
	data := readFile(t, "testdata/g0a-smoke.json")
	for _, s := range []string{"2026-12-04T14:30:00.123456789+00:00", "2026-12-04T22:30:00+08:00", "2026-12-04T14:30:00.1234567891Z"} {
		bad := bytes.Replace(data, []byte(`"2026-12-04T14:30:00.123456789Z"`), []byte(`"`+s+`"`), 1)
		if _, err := Decode(bytes.NewReader(bad)); err == nil || !strings.Contains(err.Error(), "start: "+s+" is not") {
			t.Errorf("%s: err = %v", s, err)
		}
	}
}

func TestRejectTrailingData(t *testing.T) {
	data := readFile(t, "testdata/g0a-smoke.json")
	if _, err := Decode(bytes.NewReader(append(slices.Clone(data), "{}"...))); err == nil || !strings.Contains(err.Error(), "after") {
		t.Errorf("trailing {}: err = %v", err)
	}
	if _, err := Decode(bytes.NewReader(append(slices.Clone(data), " \n\t\n"...))); err != nil {
		t.Errorf("trailing space: %v", err)
	}
}

// indexes matches the array indexes of a path.
var indexes = regexp.MustCompile(`\[[0-9]+\]`)

// withoutEach calls check with the path of each required key of v, the
// JSON of a t in root, and root marshaled without that key. Of the keys
// whose paths differ only in array indexes, only the first is checked.
func withoutEach(root, v any, t reflect.Type, path string, seen map[string]bool, check func(path string, data []byte)) {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch v := v.(type) {
	case []any:
		for i, e := range v {
			withoutEach(root, e, t.Elem(), index(path, i), seen, check)
		}
	case map[string]any:
		if t.Kind() != reflect.Struct {
			return
		}
		for f := range t.Fields() {
			name, optional := jsonField(f)
			e, ok := v[name]
			if !ok {
				continue
			}
			p := join(path, name)
			if key := indexes.ReplaceAllString(p, "[]"); !optional && !seen[key] {
				seen[key] = true
				delete(v, name)
				data, _ := json.Marshal(root)
				check(p, data)
				v[name] = e
			}
			withoutEach(root, e, f.Type, p, seen, check)
		}
	}
}

func TestRequiredFields(t *testing.T) {
	for _, file := range fixtures(t) {
		t.Run(filepath.Base(file), func(t *testing.T) {
			t.Parallel()
			dec := json.NewDecoder(bytes.NewReader(readFile(t, file)))
			dec.UseNumber()
			var root any
			if err := dec.Decode(&root); err != nil {
				t.Fatal(err)
			}
			var found []string
			withoutEach(root, root, reflect.TypeFor[Run](), "", map[string]bool{}, func(path string, data []byte) {
				found = append(found, path)
				if _, err := Decode(bytes.NewReader(data)); err == nil || !strings.Contains(err.Error(), path+": missing") {
					t.Errorf("without %s: err = %v", path, err)
				}
			})
			for _, key := range []string{"schemaVersion", "caseID", "runID", "attempt", "purpose", "environment", "start", "end"} {
				if !slices.Contains(found, key) {
					t.Errorf("%s is not required", key)
				}
			}
		})
	}
	// A null is not a value: attempt would decode as 0.
	data := bytes.Replace(readFile(t, "testdata/g0a-smoke.json"), []byte(`"attempt": 1`), []byte(`"attempt": null`), 1)
	if _, err := Decode(bytes.NewReader(data)); err == nil || !strings.Contains(err.Error(), "attempt: ") {
		t.Errorf("attempt null: err = %v", err)
	}
}

func TestEncodeInvalid(t *testing.T) {
	r := fixture(t, "g0a-smoke")
	r.SchemaVersion = 99
	var out bytes.Buffer
	if err := r.Encode(&out); err == nil || out.Len() > 0 {
		t.Errorf("err = %v, wrote %q", err, out.String())
	}
}

func TestRejectDuplicateNestedKeys(t *testing.T) {
	data := bytes.Replace(readFile(t, "testdata/g0a-baseline.json"), []byte(`"kernelDrops": `), []byte(`"kernelDrops": 7, "kernelDrops": `), 1)
	if _, err := Decode(bytes.NewReader(data)); err == nil || !strings.Contains(err.Error(), "captures[0].kernelDrops: appears twice") {
		t.Errorf("err = %v", err)
	}
}

// The pjsua image prints the name of its conference bridge backend.
func TestConferenceBackend(t *testing.T) {
	data := readFile(t, "testdata/g0a-baseline.json")
	old := `"conferenceBackend": "PJMEDIA_CONF_PARALLEL_BRIDGE_BACKEND"`
	if !bytes.Contains(data, []byte(old)) {
		t.Fatalf("%s is not in the fixture", old)
	}
	for value, want := range map[string]string{
		`"PJMEDIA_CONF_SERIAL_BRIDGE_BACKEND"`: "",
		`"PJMEDIA_CONF_SWITCH_BOARD_BACKEND"`:  "",
		`"PARALLEL"`:                           "build.pjsua.conferenceBackend: \"PARALLEL\" is not one of",
		`2`:                                    "conferenceBackend",
	} {
		_, err := Decode(bytes.NewReader(bytes.Replace(data, []byte(old), []byte(`"conferenceBackend": `+value), 1)))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: err = %v", value, err)
		}
	}
}

// Encode must write only what Decode reads back as it was.
func TestEncodeOnlyJSON(t *testing.T) {
	for name, mod := range map[string]func(r *Run){
		"patch not UTF-8": func(r *Run) {
			pt := r.Build.Images[0].Upstream.Patch
			pt.Content = "flush \xff"
			pt.SHA256 = SHA256(fmt.Sprintf("%x", sha256.Sum256([]byte(pt.Content))))
		},
		"keys not UTF-8": func(r *Run) { r.Kamailio.Modparams["x\xff"], r.Kamailio.Modparams["x\xfe"] = "1", "2" },
		"NaN":            func(r *Run) { r.Directions[0].FirstRTPOffsetMs = new(math.NaN()) },
		"Inf":            func(r *Run) { r.Directions[0].FirstRTPOffsetMs = new(math.Inf(1)) },
	} {
		r := fixture(t, "g0a-baseline")
		mod(&r)
		var out bytes.Buffer
		if err := r.Validate(); err == nil {
			t.Errorf("%s: valid", name)
		}
		if err := r.Encode(&out); err == nil || out.Len() > 0 {
			t.Errorf("%s: Encode wrote %d bytes, err = %v", name, out.Len(), err)
		}
	}
	data := bytes.Replace(readFile(t, "testdata/g0a-smoke.json"), []byte(`"detail": "`), []byte("\"detail\": \"\xff"), 1)
	if _, err := Decode(bytes.NewReader(data)); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Errorf("0xff in a string: err = %v", err)
	}
}

// A file of another version may have other fields; the error says which
// version it is. Versions 1 to 9 are older and frozen.
func TestOtherVersion(t *testing.T) {
	data := readFile(t, "testdata/g0a-smoke.json")
	for other, v := range map[string]int{
		`"schemaVersion": 1,`:                    1,
		`"schemaVersion": 2,`:                    2,
		`"schemaVersion": 3,`:                    3,
		`"schemaVersion": 4,`:                    4,
		`"schemaVersion": 5,`:                    5,
		`"schemaVersion": 6,`:                    6,
		`"schemaVersion": 7,`:                    7,
		`"schemaVersion": 8,`:                    8,
		`"schemaVersion": 9,`:                    9,
		`"schemaVersion": 11, "planHash": "ab",`: 11,
		`"schemaVersion": 11, "attempt": "1",`:   11,
		// Of a key that appears twice, the last counts.
		`"schemaVersion": 10, "schemaVersion": 11,`: 11,
	} {
		bad := bytes.Replace(data, []byte(`"schemaVersion": 10,`), []byte(other), 1)
		want := fmt.Sprintf("run.json: schemaVersion is %d; read it with the commit that froze version %d", v, v)
		if _, err := Decode(bytes.NewReader(bad)); err == nil || err.Error() != want {
			t.Errorf("%s: err = %v", other, err)
		}
	}
	// No version 0 exists, and another spelling of the key is unknown.
	for old, want := range map[string]string{
		`"schemaVersion": 0,`:                      "schemaVersion: is 0, want 10",
		`"schemaVersion": 10, "SCHEMAVERSION": 9,`: "SCHEMAVERSION: unknown field",
	} {
		bad := bytes.Replace(data, []byte(`"schemaVersion": 10,`), []byte(old), 1)
		if _, err := Decode(bytes.NewReader(bad)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v", old, err)
		}
	}
}

func TestErrorOrder(t *testing.T) {
	data := bytes.Replace(readFile(t, "testdata/g0a-smoke.json"), []byte("{\n"),
		[]byte(`{"CASEID": "M01", "RunId": "20261204T143000Z-1a2b", "PURPOSE": "smoke",`+"\n"), 1)
	r := fixture(t, "g0a-baseline")
	r.Events.NGCommands, r.Events.FaultInjections = -1, -1
	seen := map[string]bool{}
	for range 50 {
		_, err := Decode(bytes.NewReader(data))
		seen[err.Error()+"\n--\n"+r.Validate().Error()] = true
	}
	if len(seen) != 1 {
		t.Errorf("%d texts for the same errors", len(seen))
	}
}

// Each error is one line that starts with its path, whatever the data hold.
func TestErrorLines(t *testing.T) {
	r := fixture(t, "g0a-baseline")
	r.Resolved.RelayPorts[0].Relay = "relay-9\nverdict.value: forged"
	err := r.Validate()
	if err == nil || strings.Contains(err.Error(), "\nverdict.value") {
		t.Errorf("err = %v", err)
	}
	data := bytes.Replace(readFile(t, "testdata/g0a-baseline.json"), []byte(`"modparams": {`), []byte(`"modparams": {"a\u001b[31m\nlab: is required": null,`), 1)
	_, err = Decode(bytes.NewReader(data))
	if err == nil || strings.ContainsAny(err.Error(), "\x1b") || strings.Contains(err.Error(), "\nlab") {
		t.Errorf("err = %q", err)
	}
}

// An image built from packages alone, such as nft-helper, is part of
// version 2; a file of version 1 that lists one is still refused.
func TestPackagesOnlyImage(t *testing.T) {
	r := fixture(t, "g0a-baseline")
	im := r.Build.Images[image(&r, "pjsua")]
	im.Name, im.Ref, im.ID = "nft-helper", OurImages+"nft-helper:1.1.3-1", ImageID("sha256:"+strings.Repeat("e", 64))
	im.Upstream = Upstream{Version: "nftables 1.1.3-1", FromPackages: true}
	r.Build.Images = append(r.Build.Images, im)
	var b bytes.Buffer
	if err := r.Encode(&b); err != nil {
		t.Fatal(err)
	}
	got, err := Decode(bytes.NewReader(b.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if i := image(&got, "nft-helper"); got.Build.Images[i].Upstream != im.Upstream {
		t.Errorf("nft-helper upstream %+v, want %+v", got.Build.Images[i].Upstream, im.Upstream)
	}
	v1 := bytes.Replace(b.Bytes(), []byte(`"schemaVersion": 10,`), []byte(`"schemaVersion": 1,`), 1)
	if _, err := Decode(bytes.NewReader(v1)); err == nil || err.Error() != "run.json: schemaVersion is 1; read it with the commit that froze version 1" {
		t.Errorf("version 1: err = %v", err)
	}
}

// FuzzDecode checks that a run Decode accepts encodes to a run.json that
// encodes again to the same bytes and decodes to the same run, up to
// empty slices and maps, which omitempty leaves out.
func FuzzDecode(f *testing.F) {
	all, err := filepath.Glob("testdata/*.json")
	if err != nil || len(all) == 0 {
		f.Fatalf("no fixtures: %v", err)
	}
	for _, path := range all {
		data, err := os.ReadFile(path)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := Decode(bytes.NewReader(data))
		if err != nil {
			return
		}
		var once, twice bytes.Buffer
		if err := r.Encode(&once); err != nil {
			t.Fatalf("Encode: %v", err)
		}
		back, err := Decode(bytes.NewReader(once.Bytes()))
		if err != nil {
			t.Fatalf("the encoded run does not decode: %v", err)
		}
		if err := back.Encode(&twice); err != nil || !bytes.Equal(twice.Bytes(), once.Bytes()) {
			t.Errorf("encoded again: %v\n%s\nwant\n%s", err, twice.Bytes(), once.Bytes())
		}
		nilEmpty(reflect.ValueOf(&r))
		nilEmpty(reflect.ValueOf(&back))
		if !reflect.DeepEqual(back, r) {
			t.Errorf("the encoded run decodes to another run:\n%s", once.Bytes())
		}
	})
}

// nilEmpty sets each empty slice and map that v reaches to nil.
func nilEmpty(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			nilEmpty(v.Elem())
		}
	case reflect.Struct:
		for i := range v.NumField() {
			nilEmpty(v.Field(i))
		}
	case reflect.Slice:
		for i := range v.Len() {
			nilEmpty(v.Index(i))
		}
		if v.Len() == 0 {
			v.SetZero()
		}
	case reflect.Map:
		if v.Len() == 0 {
			v.SetZero()
		}
	}
}
