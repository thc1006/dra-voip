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

package suite

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Scratch holds the suites of unapproved oracles, whose runs are no evidence.
const Scratch = "_output/scratch"

// OracleSHA256 returns the SHA-256 of the oracle-v1.json at path, and
// whether it is approved. A file that is not approved is an error unless
// allowUnapproved, and so is one with no batch for env.
func OracleSHA256(path string, env runjson.Environment, allowUnapproved bool) (sum runjson.SHA256, approved bool, err error) {
	p, s, err := oracle.LoadApproved(path)
	approved = err == nil
	if !approved && allowUnapproved {
		p, s, err = oracle.Load(path)
	}
	if err != nil {
		return "", false, err
	}
	if _, err := p.Batch(string(env)); err != nil {
		return "", false, fmt.Errorf("%s: %w", path, err)
	}
	return runjson.SHA256(s), approved, nil
}

// New makes the directory of suite s under root, named by its ID, and
// saves s there. A suite with Unapproved set goes only under Scratch.
func New(root string, s Suite) (string, error) {
	if s.Unapproved && root != Scratch {
		return "", errors.New("a suite of an oracle that is not approved goes under " + Scratch)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	dir := filepath.Join(root, s.ID)
	if err := os.Mkdir(dir, 0o755); err != nil {
		return "", err
	}
	return dir, s.Save(dir)
}
