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
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
)

// Approved maps the SHA-256 of each approved oracle-v1.json to a note on
// its approval. The change that approves a file adds its hash here and a
// copy of it as approved/<sha256>.json.
var Approved = map[string]string{
	"d9677a3cbd56120733414244d6fcde8e0c5250aec07529ba60ff8fa22ee2ff6d": "g0a-podman batch from suite 20261210T101414Z-43e7, 40 calls; approved by the maintainer on 2026-12-10",
	"4104a4ef0bbbf2a31f76fc10c428c41d511388a3d88545bc6a55bde8fa7c563d": "revises d9677a3c with the g0a-docker batch from suite 20261210T202604Z-7cac, 39 of 41 calls; approved by the maintainer on 2026-12-12",
	"d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae": "revises 4104a4ef with the g0b batch from suite 20261211T220005Z-9499, 35 of 35 calls; approved by the maintainer on 2026-12-12",
}

//go:embed all:approved
var approved embed.FS

// LoadApproved is Load for baselines: it refuses a file that is not
// approved, has no approved copy or whose calibration does not hold.
func LoadApproved(path string) (Params, string, error) { return loadApproved(approved, path) }

func loadApproved(fsys fs.FS, path string) (Params, string, error) {
	p, sum, err := Load(path)
	if err != nil {
		return Params{}, "", err
	}
	// The copy is what evidence is later checked against.
	if _, err := loadByHash(fsys, sum); err != nil {
		return Params{}, "", fmt.Errorf("%s: %w", path, err)
	}
	if problems := p.Check(); len(problems) > 0 {
		return Params{}, "", fmt.Errorf("%s: %s", path, errors.Join(toErrors(problems)...))
	}
	return p, sum, nil
}

// LoadByHash returns the approved copy whose SHA-256 is sha, which a run
// recorded, so that evidence is checked against the file it ran with.
func LoadByHash(sha string) (Params, error) { return loadByHash(approved, sha) }

func loadByHash(fsys fs.FS, sha string) (Params, error) {
	if _, ok := Approved[sha]; !ok {
		return Params{}, fmt.Errorf("oracle: sha256 %s is not approved", sha)
	}
	b, err := fs.ReadFile(fsys, "approved/"+sha+".json")
	if err != nil {
		return Params{}, err
	}
	if h := sha256.Sum256(b); hex.EncodeToString(h[:]) != sha {
		return Params{}, fmt.Errorf("oracle: approved/%s.json has sha256 %x", sha, h)
	}
	return Decode(bytes.NewReader(b))
}

// checkCopies returns the problems of the approved copies in fsys: a
// hash in Approved without a copy that decodes, or a file in approved/
// that is not the copy of an approved hash.
func checkCopies(fsys fs.FS) []error {
	var errs []error
	for _, sha := range slices.Sorted(maps.Keys(Approved)) {
		if _, err := loadByHash(fsys, sha); err != nil {
			errs = append(errs, err)
		}
	}
	entries, err := fs.ReadDir(fsys, "approved")
	if err != nil {
		return append(errs, err)
	}
	for _, e := range entries {
		sha, ok := strings.CutSuffix(e.Name(), ".json")
		if _, approved := Approved[sha]; e.Name() != ".gitkeep" && (!ok || !approved) {
			errs = append(errs, fmt.Errorf("oracle: approved/%s is not the copy of an approved file", e.Name()))
		}
	}
	return errs
}

func toErrors(ss []string) []error {
	errs := make([]error, len(ss))
	for i, s := range ss {
		errs[i] = errors.New(s)
	}
	return errs
}
