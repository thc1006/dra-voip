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

// Command m04 is the Go side of M04's kind driver, test/e2e/g2/m04/m04.sh:
// plan prints the plan that adds a block to record NAME of the
// EndpointOwnership list in FILE, with media ports from PORT on of the
// address IP if given, and judge prints the verdict of the run
// in DIR and its reasons, and exits 1 unless it passes; judge -load judges
// a run of the load variant.
//
//	m04 plan FILE NAME [IP:PORT]
//	m04 judge [-load] DIR
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"os"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g2/m04"
)

const usage = "usage: m04 plan FILE NAME [IP:PORT] | m04 judge [-load] DIR"

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) >= 3 && len(args) <= 4 && args[0] == "plan":
		var public netip.AddrPort
		var err error
		if len(args) == 4 {
			if public, err = netip.ParseAddrPort(args[3]); err != nil {
				err = fmt.Errorf("%q: %w", args[3], err)
			}
		}
		if err == nil {
			err = printPlan(stdout, args[1], args[2], public)
		}
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "m04: %v\n", err)
			return 1
		}
		return 0
	case len(args) == 2 && args[0] == "judge" || len(args) == 3 && args[0] == "judge" && args[1] == "-load":
		judge := m04.Judge
		if len(args) == 3 {
			judge = m04.JudgeLoad
		}
		result, reasons := judge(args[len(args)-1])
		_, _ = fmt.Fprintln(stdout, result)
		for _, r := range reasons {
			_, _ = fmt.Fprintln(stdout, r)
		}
		if result != m04.Pass {
			return 1
		}
		return 0
	}
	_, _ = fmt.Fprintln(stderr, usage)
	return 2
}

// printPlan writes to w the plan that adds a block to record name of the
// list in file, as m04.AddPlan has it.
func printPlan(w io.Writer, file, name string, public netip.AddrPort) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var eos v1alpha1.EndpointOwnershipList
	if err := json.Unmarshal(b, &eos); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	p, err := m04.AddPlan(eos.Items, name, public)
	if err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(p)
}
