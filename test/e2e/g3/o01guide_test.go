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
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

func commandLine(command string, rc int) string {
	return fmt.Sprintf(`{"guide": %q, "command": %q, "listed": true, "rc": %d}`+"\n", command, command, rc)
}

// stepLines are the records of each step of variant but that at without.
func stepLines(variant string, without int) string {
	var b strings.Builder
	for i, step := range guideSteps[variant] {
		if i != without {
			b.WriteString(commandLine(step+"x", 0))
		}
	}
	return b.String()
}

// judgeGuide judges a run of variant with commands, and with unmet if there
// is one.
func judgeGuide(t *testing.T, variant, commands, unmet string) runjson.JudgmentResult {
	t.Helper()
	dir := filepath.Join(t.TempDir(), variant)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string]string{"commands.jsonl": commands, "unmet.txt": unmet} {
		if b == "" {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return guideWorks(dir).Result
}

func TestO01Guide(t *testing.T) {
	const cut = `{"guide": "`
	steps := stepLines("maintenance", -1)
	for _, tt := range []struct {
		name, commands, unmet string
		want                  runjson.JudgmentResult
	}{
		{"whole", steps, "", "holds"},
		{"a command that failed at first", commandLine("kubectl cordon x", 1) + steps, "", "holds"},
		{"a command that failed", steps + commandLine("kubectl cordon x", 1), "", "fail"},
		{"a command that failed, the commands cut", commandLine("x", 1) + cut, "", "fail"},
		{"a lost ssh", steps + commandLine(hostStep, 255), "", "void"},
		{"a lost ssh after a command that failed", steps + commandLine("kubectl cordon x", 1) + commandLine(hostStep, 255), "", "fail"},
		{"a host command that failed", steps + commandLine(hostStep, 1), "", "fail"},
		{"status 255 without ssh", steps + commandLine("kubectl cordon x", 255), "", "fail"},
		{"a state not reached", steps, "no x within 1 s\n", "fail"},
		{"a state not reached, no commands", "", "no x within 1 s\n", "fail"},
		{"a command the guide does not have", steps + `{"command": "x", "rc": 0}`, "", "void"},
		{"a command without its status", steps + `{"command": "x", "listed": true}`, "", "void"},
		{"the commands cut", steps + cut, "", "void"},
		{"no commands", "", "", "void"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := judgeGuide(t, "maintenance", tt.commands, tt.unmet); got != tt.want {
				t.Errorf("o01-guide is %s, want %s", got, tt.want)
			}
		})
	}
}

// A run is void if it lacks one of the commands in its variant's guideSteps.
func TestO01Commands(t *testing.T) {
	const (
		access   = "kubectl get endpointownership <record> -o json |\n  nftrules -node <node> -access <address> >access.nft"
		counters = "kubectl get endpointownership <record> -o json | nftrules -node <node> >counters.nft"
	)
	for variant, commands := range map[string][]string{
		"maintenance": slices.Concat([]string{access}, drainSteps, uncordonSteps),
		"reboot":      slices.Concat([]string{access}, drainSteps, []string{counters, access}, uncordonSteps),
		"kamailio": slices.Concat([]string{access, access}, relaySteps, relaySteps,
			[]string{"kubectl get controlterm kamailio-0 -o json", "kubectl delete pod -n <namespace> <pod>", "kubectl drain <node>"}, uncordonSteps,
			[]string{"kubectl get controlterm kamailio-0 -o json", "kubectl get controlterms -o json", "kubectl get relayepochs -o json"}, uncordonSteps),
		"unregistered": {
			access,
			"kubectl cordon <node>",
			"kubectl get node <node> -o jsonpath='{.spec.unschedulable}'",
			"kubectl get pods -A --field-selector spec.nodeName=<node>",
			"kubectl delete pod -n <namespace> <pod>",
			"kubectl get relayepochs -o json",
			"kubectl get pods -A --field-selector spec.nodeName=<node>",
			"kubectl get resourceslices --field-selector spec.nodeName=<node>",
			"dra-voip-plan retire -record <record> -block <block> -witness-source <source>",
			"kubectl get endpointownership <record> -o json | jq .spec",
			"kubectl get resourceslices --field-selector spec.nodeName=<node>",
			"dra-voip-plan retire -record <record> -block <block> -witness-source <source>",
			"ip -4 -o addr show\ncat /proc/sys/net/ipv4/ip_local_port_range",
			"dra-voip-plan plan -inventory <inventory> -o <plan>",
			"dra-voip-plan add-block -plan <plan> -record <record> -witness-source <source>",
			counters, access,
			"kubectl get resourceslices --field-selector spec.nodeName=<node>",
			"kubectl drain <node> --ignore-daemonsets",
			"kubectl get pods -n dra-voip-system -o wide --field-selector spec.nodeName=<node>",
			"kubectl get resourceslices --field-selector spec.nodeName=<node>",
			"kubectl get blockquarantines -o json",
			"kubectl get relaydrains -o json",
			"kubectl uncordon <node>",
		},
		"retire": {
			access,
			"kubectl delete pod -n <namespace> <pod>",
			"dra-voip-plan retire -record <record> -block <block> -witness-source <source>",
			"kubectl get endpointownership <record> -o json | jq .spec",
			"kubectl get resourceslices --field-selector spec.nodeName=<node>",
			"dra-voip-plan retire -record <record> -block <block> -witness-source <source>",
			"ip -4 -o addr show\ncat /proc/sys/net/ipv4/ip_local_port_range",
			"dra-voip-plan plan -inventory <inventory> -o <plan>",
			"dra-voip-plan add-block -plan <plan> -record <record> -witness-source <source>",
			counters, access,
			"kubectl get resourceslices --field-selector spec.nodeName=<node>",
		},
	} {
		run := func(without int) runjson.JudgmentResult {
			var b strings.Builder
			for i, c := range commands {
				if i != without {
					b.WriteString(commandLine(c, 0))
				}
			}
			return judgeGuide(t, variant, b.String(), "")
		}
		if got := run(-1); got != "holds" {
			t.Errorf("%s: o01-guide is %s, want holds", variant, got)
		}
		for i, c := range commands {
			if got := run(i); got != "void" {
				t.Errorf("%s without command %d, %q: o01-guide is %s, want void", variant, i, c, got)
			}
		}
	}
}

// Each step of the guide has to have its record, in the guide's order.
func TestO01Steps(t *testing.T) {
	for variant, steps := range guideSteps {
		for i, step := range steps {
			if got := judgeGuide(t, variant, stepLines(variant, i), ""); got != "void" {
				t.Errorf("%s without step %q: o01-guide is %s, want void", variant, step, got)
			}
			if i == len(steps)-1 {
				continue
			}
			if got := judgeGuide(t, variant, stepLines(variant, i)+commandLine(step+"x", 0), ""); got != "void" {
				t.Errorf("%s with step %q last: o01-guide is %s, want void", variant, step, got)
			}
		}
	}
}
