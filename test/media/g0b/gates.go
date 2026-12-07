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

package g0b

import (
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// GateNames are the gates of this version, in the order a run takes them.
var GateNames = []string{
	"lab-build", "needs-revert", "lab-snapshot-state", "clean-start", "monitor-ready",
	"bridge-netfilter", "lab-table", "lab-table-counter", "libvirt-tables", "libvirt-rules", "mgmt-route",
	"ip-forward", "kernel-taint", "kernel-release", "libvirt-version", "host-memory",
	"boot-files", "clocksource", lab.ConvergenceGate, "epsilon-rel", "probe-coverage", "image-id",
}

// gateOf is the gate a reason names.
func gateOf(r string) string {
	_, rest, _ := strings.Cut(r, "/")
	g, _, _ := strings.Cut(rest, ":")
	return g
}

// Outcomes is every gate of GateNames: run if it is in ran, ok if no
// reason names it.
func Outcomes(ran, reasons []string) []lab.GateOutcome {
	var out []lab.GateOutcome
	for _, g := range GateNames {
		o := lab.GateOutcome{Name: g, Ran: slices.Contains(ran, g)}
		var why []string
		for _, r := range reasons {
			if gateOf(r) == g {
				why = append(why, r)
			}
		}
		o.OK, o.Reason = o.Ran && len(why) == 0, strings.Join(why, "; ")
		if !o.Ran {
			o.Reason = ""
		}
		out = append(out, o)
	}
	return out
}
