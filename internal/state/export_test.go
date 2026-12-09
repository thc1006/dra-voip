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
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// The payload of a line, decoded, is the stored bytes exactly.
func TestExportedPayload(t *testing.T) {
	files := bs("rec", testRecord, "files")
	key := []byte("k")
	text := []byte("<a href=\"x\">&amp;  \t🎉</a>\n")
	flipped := Seal(files, key, Header{KindFile, payloadV1, Raw}, text)
	flipped[headerLen] ^= 1
	for _, tc := range []struct {
		name    string
		path    [][]byte
		value   []byte
		payload []byte
		hex     bool
		crc     bool
	}{
		{"outside file", files, Seal(files, key, Header{KindFile, payloadV1, Raw}, text), text, false, true},
		{"binary", metaPath, Seal(metaPath, key, Header{KindSchema, payloadV1, Binary}, binary.BigEndian.AppendUint32(nil, 1)), []byte{0, 0, 0, 1}, true, true},
		{"crc32c mismatch", files, flipped, flipped[headerLen : len(flipped)-4], true, false},
		{"no envelope", files, []byte("DV"), []byte("DV"), true, false},
	} {
		l := exported(tc.path, key, tc.value)
		got := []byte(l.Payload)
		if l.Hex {
			got, _ = hex.DecodeString(l.Payload)
		}
		var back exportLine
		b, _ := json.Marshal(l)
		if err := json.Unmarshal(b, &back); err != nil || back.Payload != l.Payload {
			t.Errorf("%s: %s does not decode to the payload: %v", tc.name, b, err)
		}
		if !bytes.Equal(got, tc.payload) || l.Hex != tc.hex || l.CRC32C != tc.crc || l.SHA256 != hexSHA(tc.payload) {
			t.Errorf("%s: line %+v, want payload %q, hex %t, crc32c %t", tc.name, l, tc.payload, tc.hex, tc.crc)
		}
	}
}

// An export is a head and then one line for each value the database holds.
func TestExport(t *testing.T) {
	path, _ := scenarioFile(t)
	var out bytes.Buffer
	if code := Command([]string{"export", path, testMeta.ProductUUID}, &out, &out); code != 0 {
		t.Fatalf("export: exit %d: %s", code, out.String())
	}
	sc := bufio.NewScanner(&out)
	sc.Buffer(nil, 1<<20)
	sc.Scan()
	var head exportHead
	if err := json.Unmarshal(sc.Bytes(), &head); err != nil || head.Format != "dra-voip-state-export" || head.Version != 1 ||
		head.PageSize != 4096 || head.Verify.Verdict != 0 || head.Verify.Schema != TargetSchema {
		t.Errorf("head %s: %v", sc.Bytes(), err)
	}
	var lines []string
	for sc.Scan() {
		var l exportLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil || !l.CRC32C || l.Error != "" {
			t.Errorf("line %s: %v", sc.Bytes(), err)
		}
		lines = append(lines, strings.Join(append(l.Path, l.Key), "/"))
	}
	var want []string
	for _, v := range storedValues(t) {
		p := []string{}
		for _, b := range append(v.path, v.key) {
			p = append(p, hex.EncodeToString(b))
		}
		want = append(want, strings.Join(p, "/"))
	}
	slices.Sort(lines)
	if slices.Sort(want); !slices.Equal(lines, want) {
		t.Errorf("values\n%q\nwant\n%q", lines, want)
	}
}
