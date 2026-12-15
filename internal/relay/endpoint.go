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

package relay

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// ReadEndpoint reads endpoint.json in dir: a regular file with the mode
// the node writes, one line, decoded strictly, of this build's authority.
func ReadEndpoint(dir string) (files.Endpoint, error) {
	f, err := os.OpenFile(filepath.Join(dir, files.EndpointName), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return files.Endpoint{}, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return files.Endpoint{}, err
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm() != files.EndpointMode {
		return files.Endpoint{}, fmt.Errorf("%s has mode %v, not a regular file of %v", files.EndpointName, fi.Mode(), files.EndpointMode)
	}
	b, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return files.Endpoint{}, err
	}
	line, ok := bytes.CutSuffix(b, []byte("\n"))
	if !ok {
		return files.Endpoint{}, errors.New(files.EndpointName + " does not end in a newline")
	}
	e, err := files.DecodeEndpointJSON(line)
	if err == nil && e.Authority != string(endpoint.BuildAuthority) {
		err = fmt.Errorf("%s: authority %q, but this relay is granted by %q", files.EndpointName, e.Authority, endpoint.BuildAuthority)
	}
	return e, err
}
