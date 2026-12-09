//go:build e2e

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
	"flag"
	"path/filepath"
	"strings"
	"testing"
)

var (
	env      = flag.String("env", "kind", "where the cases run; only kind so far")
	evidence = flag.String("evidence", "", "the evidence directory")
)

// TestG1 runs the G1 cases, each variant on a cluster of its own.
//
//	go test ./test/e2e/g1 -tags e2e -count=1 -timeout 60m -run 'TestG1/K01$' -args -evidence=DIR
func TestG1(t *testing.T) {
	if *env != "kind" || *evidence == "" {
		t.Fatalf("needs -env=kind and -evidence, not %q and %q", *env, *evidence)
	}
	out, err := command(".", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		t.Fatal(err)
	}
	root := strings.TrimSpace(string(out))
	t.Run("K01", func(t *testing.T) {
		imgs := images(t, root)
		for _, v := range []string{"fwd-del", "rev-del"} {
			t.Run(v, func(t *testing.T) {
				newCluster(t, root, filepath.Join(*evidence, "K01", v, "cluster"), imgs)
			})
		}
	})
}
