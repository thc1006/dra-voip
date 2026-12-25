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

package g1

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// judgedVersion is the version of the files in judged/. It goes up when
// the input of a judge changes.
const judgedVersion = 1

type judgedFile struct {
	Version int             `json:"version"`
	Input   json.RawMessage `json:"input"`
}

// EncodeJudged returns the file that keeps in, the input of a judge.
func EncodeJudged(in any) ([]byte, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	return json.Marshal(judgedFile{Version: judgedVersion, Input: b})
}

// ReadJudged reads the input of a judge from path in the run directory dir,
// whose run.json lists files. It refuses a file that is not listed or has
// another size or SHA-256, one of another version, one with a field that T
// lacks, and one without a field that T always writes, which would be read
// as zero.
func ReadJudged[T any](dir, path string, files []runjson.File) (T, error) {
	var in T
	file := filepath.Join(dir, filepath.FromSlash(path))
	b, err := os.ReadFile(file)
	if err != nil {
		return in, err
	}
	i := slices.IndexFunc(files, func(f runjson.File) bool { return string(f.Path) == path })
	if i < 0 {
		return in, fmt.Errorf("run.json does not list %s", file)
	}
	if sum := fmt.Sprintf("%x", sha256.Sum256(b)); sum != string(files[i].SHA256) || int64(len(b)) != files[i].Bytes {
		return in, fmt.Errorf("%s has %d bytes and SHA-256 %s, but run.json lists %d and %s", file, len(b), sum, files[i].Bytes, files[i].SHA256)
	}
	var f judgedFile
	if err := json.Unmarshal(b, &f); err != nil {
		return in, fmt.Errorf("%s: %w", file, err)
	}
	if f.Version != judgedVersion {
		return in, fmt.Errorf("%s has version %d, not %d", file, f.Version, judgedVersion)
	}
	d := json.NewDecoder(bytes.NewReader(f.Input))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return in, fmt.Errorf("%s: %w", file, err)
	}
	// A field the file lacks shows when what was read is encoded again.
	if again, err := EncodeJudged(in); err != nil || !bytes.Equal(again, b) {
		return in, fmt.Errorf("%s lacks a field of %T, or was not written by EncodeJudged (%v)", file, in, err)
	}
	return in, nil
}
