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

// Command soak judges the run that test/e2e/g2/soak/soak.sh left in DIR:
// it prints each observation with its reasons, and exits 1 unless all hold.
//
//	soak judge DIR
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/thc1006/dra-voip/test/e2e/g2/soak"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) != 2 || args[0] != "judge" {
		_, _ = fmt.Fprintln(stderr, "usage: soak judge DIR")
		return 2
	}
	code := 0
	for _, o := range soak.Judge(args[1]) {
		_, _ = fmt.Fprintf(stdout, "%s: %s\n", o.Kind, o.Result)
		for _, r := range o.Reasons {
			_, _ = fmt.Fprintf(stdout, "  %s\n", r)
		}
		if o.Result != "holds" {
			code = 1
		}
	}
	return code
}
