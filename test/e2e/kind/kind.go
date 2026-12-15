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

// Package kind is the harness of the e2e cases that run on kind.
package kind

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

// WaitFor calls ok until it returns true, for at most d, and returns how
// long that took. Between calls it sleeps an eighth of the time waited so
// far, at least 500 ms and at most 2 s.
func WaitFor(d time.Duration, ok func() bool) (time.Duration, bool) {
	start := time.Now()
	for !ok() {
		waited := time.Since(start)
		if waited > d {
			return waited, false
		}
		time.Sleep(min(max(waited/8, 500*time.Millisecond), 2*time.Second))
	}
	return time.Since(start), true
}

// Command runs a program from the repository root and returns its stdout.
func Command(root, name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, stderr.Bytes())
	}
	return out, nil
}

// Objects decodes the objects of a watch file, in the order it got them.
func Objects[T any](file string) ([]T, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []T
	for d := json.NewDecoder(f); ; {
		var e struct{ Object T }
		if err := d.Decode(&e); errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return out, err
		}
		out = append(out, e.Object)
	}
}

// ImageRecord is the record hack/build-images.sh writes of an image it
// builds, _output/images/<name>.json.
type ImageRecord struct {
	Image, ImageID string
	Upstream       struct{ Version, Commit string }
}
