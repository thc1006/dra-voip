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

package chart

import (
	"cmp"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/thc1006/dra-voip/deployments/helm/dra-voip/helmtest"
)

// kubectlVerbs maps a kubectl command to the verb it asks for; a get
// without a name is a list.
var kubectlVerbs = map[string]string{"get": "get", "create": "create", "delete": "delete",
	"replace": "update", "patch": "patch", "edit": "patch"}

// manifestKind finds the kind of the object that jq or a heredoc writes.
var manifestKind = regexp.MustCompile(`kind: "?(\w+)`)

// inlineKubectl finds a kubectl command in a code span of the text.
var inlineKubectl = regexp.MustCompile("`(kubectl [^`]*)`")

// docPerms returns the verbs that the kubectl commands in the code blocks
// and code spans of doc ask for on the kinds in resources, by the section
// they are in. A line indented more than the command's first line, or in
// a heredoc, goes on that command.
func docPerms(doc string, resources map[string]string) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	var section, pipeline string
	add := func() {
		var first string
		for cmd := range strings.FieldsFuncSeq(strings.ReplaceAll(pipeline, "$(", "|"), func(r rune) bool { return r == '|' }) {
			f := shellFields(cmd)
			if len(f) < 3 || f[0] != "kubectl" || kubectlVerbs[f[1]] == "" {
				continue
			}
			var args []string
			for i := 2; i < len(f); i++ {
				switch {
				case slices.Contains([]string{"-o", "-n", "-l", "-f", "--field-selector", "--raw"}, f[i]):
					i++
				case !strings.HasPrefix(f[i], "-"):
					args = append(args, f[i])
				}
			}
			kind, verb := first, kubectlVerbs[f[1]]
			if len(args) > 0 {
				kind = args[0]
			}
			if m := manifestKind.FindStringSubmatch(pipeline); m != nil && slices.Contains(f, "-") {
				kind = m[1]
			}
			first = cmp.Or(first, kind)
			if verb == "get" && len(args) < 2 {
				verb = "list"
			}
			if res := resources[strings.ToLower(kind)]; res != "" {
				p := "dra.voip/" + res + " " + verb
				if out[p] == nil {
					out[p] = map[string]bool{}
				}
				out[p][section] = true
			}
		}
		pipeline = ""
	}
	indent, block, heredoc := -1, false, false
	for line := range strings.Lines(doc) {
		trimmed := strings.TrimSpace(line)
		switch {
		case heredoc:
			heredoc = trimmed != "EOF"
		case strings.HasPrefix(line, "## "):
			section = strings.ReplaceAll(strings.ToLower(trimmed[3:]), " ", "-")
			continue
		case strings.HasPrefix(trimmed, "```"):
			add()
			indent, block = -1, !block
			continue
		case !block:
			for _, m := range inlineKubectl.FindAllStringSubmatch(line, -1) {
				pipeline = m[1]
				add()
			}
			continue
		case indent < 0 || len(line)-len(strings.TrimLeft(line, " ")) <= indent:
			add()
			indent = len(line) - len(strings.TrimLeft(line, " "))
		}
		heredoc = heredoc || strings.Contains(line, "<<EOF")
		pipeline += line
	}
	return out
}

// shellFields splits s into words at spaces outside quotes, as a shell
// does, without expansions.
func shellFields(s string) []string {
	var out []string
	var w strings.Builder
	var quote rune
	word := false
	for _, r := range s {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			w.WriteRune(r)
		case r == '\'' || r == '"':
			quote, word = r, true
		case strings.ContainsRune(" \t\n\\", r):
			if word {
				out = append(out, w.String())
				w.Reset()
			}
			word = false
		default:
			w.WriteRune(r)
			word = true
		}
	}
	if word {
		out = append(out, w.String())
	}
	return out
}

// TestDocPerms covers each form of command that docPerms reads.
func TestDocPerms(t *testing.T) {
	resources := map[string]string{"relay": "relays", "relays": "relays", "controlterm": "controlterms", "relaydrain": "relaydrains"}
	for _, tc := range []struct{ name, doc, want string }{
		{"get by name", "## A b\n```\nkubectl get controlterm kamailio-0 -o jsonpath='{.spec.term} {.x}'\n```\n", "dra.voip/controlterms get a-b"},
		{"list", "## A\n```\nkubectl get relays -n <ns> -o json |\n  jq -r '.items[] | .metadata.name'\n```\n", "dra.voip/relays list a"},
		{"inline delete", "## A\nRun `kubectl delete relaydrain <request>` first.\n", "dra.voip/relaydrains delete a"},
		{"replace of a get", "## A\n```\nkubectl get controlterm x -o json |\n  jq '.spec.recovery = {}' |\n  kubectl replace -f -\n```\n",
			"dra.voip/controlterms get a,dra.voip/controlterms update a"},
		{"heredoc", "## A\n```\nkubectl create -f - <<EOF\nkind: RelayDrain\nspec:\n  requester: \"$(kubectl auth whoami)\"\nEOF\n```\n", "dra.voip/relaydrains create a"},
		{"jq manifest", "## A\n```\nkubectl get configmap c -o json |\n  jq '{kind: \"Relay\"}' |\n  kubectl create -f -\n```\n", "dra.voip/relays create a"},
		{"patch and edit", "## A\n```\nkubectl patch relay r --type merge -p '{}'\nkubectl edit relaydrain d\nkubectl get pods -A\n```\n",
			"dra.voip/relaydrains patch a,dra.voip/relays patch a"},
	} {
		var got []string
		for p, sections := range docPerms(tc.doc, resources) {
			for s := range sections {
				got = append(got, p+" "+s)
			}
		}
		slices.Sort(got)
		if want := strings.Split(tc.want, ","); !slices.Equal(got, want) {
			t.Errorf("%s: docPerms = %q, want %q", tc.name, got, want)
		}
	}
}

// TestOperationsAdminUses compares the verbs that the kubectl commands of
// docs/operations.md ask for on dra.voip kinds with the doc: rows of
// helmtest.AdminUses, both ways.
func TestOperationsAdminUses(t *testing.T) {
	files, err := filepath.Glob("crds/*.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("crds/*.yaml: %v, %d files", err, len(files))
	}
	resources := map[string]string{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var crd struct {
			Spec struct {
				Group string
				Names struct{ Plural, Singular, Kind string }
			}
		}
		if err := yaml.Unmarshal(b, &crd); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if n := crd.Spec.Names; crd.Spec.Group == "dra.voip" {
			for _, name := range []string{n.Plural, n.Singular, strings.ToLower(n.Kind)} {
				resources[name] = n.Plural
			}
		}
	}
	doc, err := os.ReadFile("../../../docs/operations.md")
	if err != nil {
		t.Fatal(err)
	}
	got := docPerms(string(doc), resources)
	rows := map[string]bool{}
	for _, u := range helmtest.AdminUses {
		section, ok := strings.CutPrefix(u.User, "doc:")
		if !ok || !strings.HasPrefix(u.Perm, "dra.voip/") {
			continue
		}
		rows[u.Perm] = true
		if !got[u.Perm][section] {
			t.Errorf("no command in section %s of operations.md needs %s", section, u.Perm)
		}
	}
	for _, p := range slices.Sorted(maps.Keys(got)) {
		if !rows[p] {
			t.Errorf("operations.md needs %s in %q, and no doc: row of helmtest.AdminUses names it", p, slices.Sorted(maps.Keys(got[p])))
		}
	}
}
