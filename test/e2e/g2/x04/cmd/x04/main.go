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
// test/e2e/g2/x04lab.sh: steps prints the steps of a variant, one a line;
// uas the UAs of its calls, each with its RTP port;
// guard reads a list of every SetAuthority on stdin and exits 0 when
// x04.Guard holds for CLAIM and EPOCH, else 1 with the reasons.
//
//	x04 steps VARIANT
//	x04 uas VARIANT
//	x04 guard CLAIM EPOCH
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g2/x04"
)

const usage = "usage: x04 steps VARIANT | x04 uas VARIANT | x04 guard CLAIM EPOCH"

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 3 && args[0] == "guard" {
		var l v1alpha1.SetAuthorityList
		if err := json.NewDecoder(stdin).Decode(&l); err != nil {
			_, _ = fmt.Fprintf(stderr, "x04: the SetAuthority list: %v\n", err)
			return 2
		}
		if err := x04.Guard(l.Items, args[1], args[2]); err != nil {
			_, _ = fmt.Fprintln(stdout, err)
			return 1
		}
		return 0
	}
	list := map[string]func(string) ([]string, error){"steps": x04.Steps, "uas": x04.CallUAs}
	if len(args) != 2 || list[args[0]] == nil {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	lines, err := list[args[0]](args[1])
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "x04: %v\n%s\n", err, usage)
		return 2
	}
	for _, s := range lines {
		if _, err := fmt.Fprintln(stdout, s); err != nil {
			_, _ = fmt.Fprintf(stderr, "x04: %v\n", err)
			return 1
		}
	}
	return 0
}
