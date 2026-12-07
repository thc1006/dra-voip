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

package endpoint

import (
	"encoding/hex"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"testing"
)

// readTable returns the tab-separated rows of a testdata file, keyed by
// their first field, skipping lines that start with #.
func readTable(t *testing.T, name string, fields int) map[string][]string {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string][]string{}
	for line := range strings.SplitSeq(strings.TrimSuffix(string(data), "\n"), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != fields {
			t.Fatalf("%s: %d fields, want %d: %q", name, len(f), fields, line)
		}
		if _, dup := rows[f[0]]; dup {
			t.Fatalf("%s: duplicate id %s", name, f[0])
		}
		rows[f[0]] = f
	}
	return rows
}

func parseUint(t *testing.T, s string, bits int) uint64 {
	t.Helper()
	n, err := strconv.ParseUint(s, 10, bits)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// vectorBlock builds the Block of a vectors.tsv row without validating it.
func vectorBlock(t *testing.T, in []string) Block {
	return Block{
		Realm:         in[1],
		LocalIP:       netip.MustParseAddr(in[2]),
		AdvertisedIP:  netip.MustParseAddr(in[3]),
		MediaFirst:    uint16(parseUint(t, in[4], 16)),
		MediaLast:     uint16(parseUint(t, in[5], 16)),
		GateIngress:   Listener{Transport: "UDP", BindIP: netip.MustParseAddr(in[6]), Port: uint16(parseUint(t, in[7], 16))},
		RelayBackend:  Listener{Transport: "TCP", BindIP: netip.MustParseAddr("127.0.0.1"), Port: uint16(parseUint(t, in[8], 16))},
		KamailioSetID: uint32(parseUint(t, in[9], 32)),
		Authority:     Authority(in[10]),
	}
}

// TestVectorsGolden checks the Go encoding against vectors.golden, which
// hack/endpoint-vectors.sh computes from vectors.tsv with printf and sha256sum.
func TestVectorsGolden(t *testing.T) {
	inputs := readTable(t, "vectors.tsv", 11)
	golden := readTable(t, "vectors.golden", 4)
	if len(inputs) != 14 || len(golden) != len(inputs) {
		t.Fatalf("%d inputs and %d golden rows, want 14 each", len(inputs), len(golden))
	}
	for id, in := range inputs {
		g, ok := golden[id]
		if !ok {
			t.Errorf("%s: no golden row", id)
			continue
		}
		b := vectorBlock(t, in)
		if got := hex.EncodeToString(CanonicalBytes(b)); got != g[1] {
			t.Errorf("%s: CanonicalBytes = %s, want %s", id, got, g[1])
		}
		if got := DeviceName(b); got != g[3] {
			t.Errorf("%s: DeviceName = %s, want %s", id, got, g[3])
		}
	}
}

// TestParseBlockVectors requires ParseBlock to return the same blocks.
func TestParseBlockVectors(t *testing.T) {
	for id, in := range readTable(t, "vectors.tsv", 11) {
		n := func(i int) int64 { return int64(parseUint(t, in[i], 64)) }
		got, err := ParseBlock(RawBlock{
			Realm:         in[1],
			LocalIP:       in[2],
			AdvertisedIP:  in[3],
			MediaFirst:    n(4),
			MediaLast:     n(5),
			GateIngress:   RawListener{Transport: "UDP", BindIP: in[6], Port: n(7)},
			RelayBackend:  RawListener{Transport: "TCP", BindIP: "127.0.0.1", Port: n(8)},
			KamailioSetID: n(9),
			Authority:     in[10],
		})
		if id == "set-id-4294967295" {
			if kind(err) != "undecided/D-17: kamailioSetID" {
				t.Errorf("%s: ParseBlock = %v, want undecided/D-17: kamailioSetID", id, err)
			}
			continue
		}
		if want := vectorBlock(t, in); err != nil || got != want {
			t.Errorf("%s: ParseBlock = %+v, %v; want %+v", id, got, err, want)
		}
	}
}
