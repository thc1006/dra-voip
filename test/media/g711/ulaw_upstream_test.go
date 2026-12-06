//go:build upstream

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

package g711_test

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g711"
)

const tableURL = "https://raw.githubusercontent.com/pjsip/pjproject/1ddb4e0f07f168ee7a943a2d9b7f9a59bd35d77a/pjmedia/src/pjmedia/alaw_ulaw_table.c"

var numRE = regexp.MustCompile(`-?(?:0[xX][0-9a-fA-F]+|[0-9]+)`)

// table returns the integer values of the named C array.
func table(t *testing.T, src, name string, n int) []int64 {
	t.Helper()
	_, rest, ok := strings.Cut(src, name+"[")
	if !ok {
		t.Fatalf("array %s not found", name)
	}
	_, rest, _ = strings.Cut(rest, "{")
	body, _, _ := strings.Cut(rest, "}")
	var out []int64
	for _, tok := range numRE.FindAllString(body, -1) {
		v, err := strconv.ParseInt(tok, 0, 64)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	if len(out) != n {
		t.Fatalf("%s: parsed %d values, want %d", name, len(out), n)
	}
	return out
}

func TestUpstreamTables(t *testing.T) {
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(tableURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %s", tableURL, resp.Status)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "alaw_ulaw_table.c")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	// Parse what is on disk, so the stored copy is the one tested.
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	src := string(saved)

	enc := table(t, src, "pjmedia_linear2ulaw_tab", 16384)
	bad := 0
	for i := -32768; i <= 32767; i++ {
		s := int16(i)
		if got, want := g711.EncodeULaw(s), byte(enc[(s>>2)&0x3FFF]); got != want {
			if bad++; bad <= 10 {
				t.Errorf("EncodeULaw(%d) = %#x, table has %#x", s, got, want)
			}
		}
	}
	if bad > 0 {
		t.Errorf("%d encode mismatches", bad)
	}

	dec := table(t, src, "pjmedia_ulaw2linear_tab", 256)
	for c := range 256 {
		if got := g711.DecodeULaw(byte(c)); int64(got) != dec[c] {
			t.Errorf("DecodeULaw(%#x) = %d, table has %d", c, got, dec[c])
		}
	}
}
