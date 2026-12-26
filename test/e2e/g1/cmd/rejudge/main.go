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

// Command rejudge judges runs of the G1 kind cases again from the files in
// their run directories, and prints each observation as run.json has it and
// as it is now. It exits 1 when an observation or the verdict differs, or an
// observation has no saved input, as in a run from before judged/ was
// written, and 2 when a run cannot be judged. go run exits 1 for both, so
// build it first.
//
// Usage: rejudge DIR...
package main

import (
	"fmt"
	"os"

	"github.com/thc1006/dra-voip/test/e2e/g1"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: rejudge DIR...")
		os.Exit(2)
	}
	rc := 0
	for _, dir := range os.Args[1:] {
		same, err := g1.Rejudge(os.Stdout, dir)
		switch {
		case err != nil:
			fmt.Fprintf(os.Stderr, "%s: %v\n", dir, err)
			rc = 2
		case !same:
			rc = max(rc, 1)
		}
	}
	os.Exit(rc)
}
