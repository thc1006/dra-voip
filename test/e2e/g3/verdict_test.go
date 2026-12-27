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

package g3

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
)

// M17's replaced and before-child variants are each judged by their gate
// fault judge, which fails here on the relay's binary, the first file it
// reads that its fixture lacks; replaced leaves gatefault-calls. Any other
// variant is judged by L5's, which wants m17.sh's files.
func TestM17ByVariant(t *testing.T) {
	for _, tc := range []struct {
		variant, fixture string
		binary           bool
	}{{"replaced", "m17", true}, {"before-child", "m17bc", true}, {"listen", "m17", false}} {
		dir := filepath.Join(t.TempDir(), tc.variant)
		if err := os.CopyFS(dir, os.DirFS(filepath.Join("..", "g2", "gatefault", "testdata", tc.fixture))); err != nil {
			t.Fatal(err)
		}
		// testdata keeps only the journal's start, before its zeros.
		if err := os.Truncate(filepath.Join(dir, "ng.journal"), journal.Size); err != nil {
			t.Fatal(err)
		}
		obs, err := Judges["M17"](dir)
		calls := len(obs) == 1 && obs[0].Kind == "gatefault-calls"
		if err == nil || strings.Contains(err.Error(), "image/voip-relay") != tc.binary || calls != (tc.variant == "replaced") {
			t.Errorf("%s: judged %v, %v, want an error that names image/voip-relay: %v", tc.variant, obs, err, tc.binary)
		}
	}
}

// The lab judges of the gate fault cases: NG09, from M10's run, judges as
// M10 does, and NG10, from M16's, as M16 does. All but M10's and M17's
// before-child add gatefault-calls. The fixtures are kind runs, without its
// files.
func TestGateFaultJudges(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, variant, fixture, second string
		calls                        bool
	}{
		{"M10", "sigterm", "m10", "m10-held", false},
		{"NG09", "sigterm", "m10", "m10-held", false},
		{"M11", "", "m11", "m11-held", true},
		{"M16", "", "m16", "m16-gate-ends", true},
		{"NG10", "", "m16", "m16-gate-ends", true},
		{"NG05", "", "ng05", "ng05-held", true},
		{"M17", "replaced", "m17", "m17v2-held", true},
		{"M17", "before-child", "m17bc", "m17bc-squatter", false},
	} {
		dir := filepath.Join(t.TempDir(), tc.variant)
		if err := os.CopyFS(dir, os.DirFS(filepath.Join("..", "g2", "gatefault", "testdata", tc.fixture))); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, "image"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(exe, filepath.Join(dir, "image", "voip-relay")); err != nil {
			t.Fatal(err)
		}
		for name, s := range map[string]string{"image/sbom.txt": "", "image/digest": "sha256:4c2c\n", "commit": "c0ffee\n"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		obs, err := Judges[tc.id](dir)
		if err != nil {
			t.Errorf("%s %s: %v", tc.id, tc.variant, err)
			continue
		}
		last := obs[len(obs)-1]
		if obs[1].Kind != tc.second || (last.Kind == "gatefault-calls") != tc.calls || tc.calls && last.Result != "void" {
			t.Errorf("%s %s: observations %+v, want %s second and gatefault-calls last, void: %v", tc.id, tc.variant, obs, tc.second, tc.calls)
		}
	}
}

// Each variant of NG11 is judged by its own judge: of samples without a
// dialog, each misses another one.
func TestNG11ByVariant(t *testing.T) {
	for variant, want := range map[string]string{
		"delete-delay": "x1 was not established before",
		"early":        "x1 was an early dialog at",
		"tombstone":    "x1 was not established on another relay",
	} {
		dir := filepath.Join(t.TempDir(), variant)
		if err := os.CopyFS(dir, os.DirFS("../g2/gatefault/testdata/m10")); err != nil {
			t.Fatal(err)
		}
		epoch, eerr := gatefault.ReadLine(filepath.Join(dir, "r-epoch"))
		log, lerr := os.ReadFile(filepath.Join(dir, "relay-R.log"))
		closed, cerr := gatefault.ReadClosed(log, epoch)
		if err := errors.Join(eerr, lerr, cerr); err != nil {
			t.Fatal(err)
		}
		var samples bytes.Buffer
		for at := closed.At.Add(-time.Second); at.Before(gatefault.DrainedAt(log, epoch).Add(2 * time.Second)); at = at.Add(time.Second) {
			fmt.Fprintf(&samples, "at %d\nend\n", at.UnixNano())
		}
		err := errors.Join(os.WriteFile(filepath.Join(dir, "dialogs.log"), samples.Bytes(), 0o600),
			os.WriteFile(filepath.Join(dir, "x-call-id"), []byte("x1\n"), 0o600),
			os.WriteFile(filepath.Join(dir, "r-claim.json"), []byte(`{"metadata":{"uid":"u1"}}`), 0o600))
		if err != nil {
			t.Fatal(err)
		}
		obs, err := Judges["NG11"](dir)
		if err != nil || len(obs) < 2 || obs[1].Kind != "ng11-held" || !strings.Contains(fmt.Sprint(obs[1].Reasons), want) {
			t.Errorf("%s: judged %+v, %v; want ng11-held to say %q", variant, obs, err, want)
		}
	}
	if _, err := Judges["NG11"](filepath.Join(t.TempDir(), "run")); err == nil || !strings.Contains(err.Error(), `no variant "run"`) {
		t.Errorf("an unknown variant was judged: %v", err)
	}
}
