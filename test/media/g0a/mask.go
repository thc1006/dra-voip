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

package g0a

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// hostPaths replaces run directory dir with . and $HOME, where podman's
// storage is, with ~: evidence that names a host's paths is not published.
func hostPaths(dir string) *strings.Replacer {
	var r []string
	if abs, err := filepath.Abs(dir); err == nil {
		r = append(r, abs, ".")
	}
	if home := os.Getenv("HOME"); home != "" && home != "/" {
		r = append(r, home, "~")
	}
	return strings.NewReplacer(r...)
}

// MaskPaths returns checks of run directory dir with its path and $HOME
// left out of their errors and details.
func MaskPaths(dir string, checks []Check) []Check {
	r := hostPaths(dir)
	out := make([]Check, len(checks))
	for i, c := range checks {
		c.Detail = r.Replace(c.Detail)
		if c.Err != nil {
			c.Err = errors.New(r.Replace(c.Err.Error()))
		}
		out[i] = c
	}
	return out
}

// MaskText returns text of run directory dir with its path and $HOME
// left out.
func MaskText(dir, text string) string {
	return hostPaths(dir).Replace(text)
}

// masked is s with the run's paths left out.
func (s *session) masked(text string) string {
	if s.mask == nil {
		return text
	}
	return s.mask.Replace(text)
}
