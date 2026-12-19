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

// Command x04 is the Go side of X04's and M12's lab driver,
// test/e2e/g2/x04lab.sh: steps prints the steps of a variant, one a line.
//
//	x04 steps VARIANT
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/thc1006/dra-voip/test/e2e/g2/x04"
)

const usage = "usage: x04 steps VARIANT"

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) != 2 || args[0] != "steps" {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	steps, err := x04.Steps(args[1])
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "x04: %v\n%s\n", err, usage)
		return 2
	}
	for _, s := range steps {
		if _, err := fmt.Fprintln(stdout, s); err != nil {
			_, _ = fmt.Fprintf(stderr, "x04: %v\n", err)
			return 1
		}
	}
	return 0
}
