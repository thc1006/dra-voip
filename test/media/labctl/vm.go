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

package labctl

import (
	"context"
	"fmt"
	"strings"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// onVM runs argv on lab VM v over ssh. Its output comes with any error.
func (e Env) onVM(ctx context.Context, v lab.VM, argv ...string) ([]byte, error) {
	s, err := e.SSH.Argv(v.Mgmt, argv)
	if err != nil {
		return nil, err
	}
	out, _, err := e.Exec(ctx, s, nil)
	if err != nil {
		return out, fmt.Errorf("%s: %s: %w", v.Name, strings.Join(argv, " "), err)
	}
	return out, nil
}
