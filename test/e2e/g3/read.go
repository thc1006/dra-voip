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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// readJSON decodes the file into v.
func readJSON(file string, v any) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	return nil
}

// watched returns the objects of the events that kubectl get --watch
// --output-watch-events -o json wrote to file, in their order.
func watched[T any](file string) ([]T, error) {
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
			return out, fmt.Errorf("%s: %w", file, err)
		}
		out = append(out, e.Object)
	}
}

// observation is an observation of kind that fails for each of fails,
// or else is void for each of voids, or else holds.
func observation(kind string, fails, voids []string) g1.Observation {
	o := g1.Observation{Kind: kind, Result: "holds"}
	category, why := "", fails
	switch {
	case len(fails) > 0:
		o.Result, category = "fail", "acceptance-limit"
	case len(voids) > 0:
		o.Result, category, why = "void", "observation-requirement", voids
	}
	for _, w := range why {
		o.Reasons = append(o.Reasons, runjson.Reason(fmt.Sprintf("%s/%s: %s", category, kind, w)))
	}
	return o
}
