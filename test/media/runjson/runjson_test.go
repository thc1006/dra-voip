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
	"os"
	"path/filepath"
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

func TestRequiredFields(t *testing.T) {
	data := readFile(t, "testdata/g0a-smoke.json")
	for _, key := range []string{"schemaVersion", "caseID", "runID", "attempt", "purpose", "environment", "start", "end"} {
		var m map[string]json.RawMessage
		_ = json.Unmarshal(data, &m)
		delete(m, key)
		bad, _ := json.Marshal(m)
		if _, err := Decode(bytes.NewReader(bad)); err == nil || !strings.Contains(err.Error(), key+": ") {
			t.Errorf("without %s: err = %v", key, err)
		}
	}
	// A null is not a value: attempt would decode as 0.
	bad := bytes.Replace(data, []byte(`"attempt": 1`), []byte(`"attempt": null`), 1)
	if _, err := Decode(bytes.NewReader(bad)); err == nil || !strings.Contains(err.Error(), "attempt: ") {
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
