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

// kubectlVerbs maps a kubectl command to the verbs it asks for; a get
// without a name is a list. A patch, edit, label or annotate first gets
// the object.
var kubectlVerbs = map[string][]string{"get": {"get"}, "create": {"create"}, "delete": {"delete"},
	"replace": {"update"}, "patch": {"get", "patch"}, "edit": {"get", "patch"},
	"label": {"get", "patch"}, "annotate": {"get", "patch"}}

// valueFlags are the kubectl flags whose value is the next word, and
// boolFlags the ones without a value that ask for no other verb.
var valueFlags = []string{"-o", "-n", "-l", "-f", "-p", "-c", "--field-selector", "--raw",
	"--namespace", "--for", "--selector", "--type"}
var boolFlags = []string{"-A", "--force", "--ignore-daemonsets", "--overwrite"}

// manifestKind finds the kind of the object that jq or a heredoc writes.
var manifestKind = regexp.MustCompile(`kind: "?(\w+)`)

// inlineKubectl finds a kubectl command in a code span of a paragraph.
var inlineKubectl = regexp.MustCompile("`(kubectl\\s[^`]*)`")

// docPerms returns the verbs that the kubectl commands in the code blocks
// and code spans of doc ask for on the kinds in resources, by the section
// they are in. A line indented more than the command's first line, or in
// a heredoc, goes on that command. A command it cannot read is
// "unread: COMMAND".
func docPerms(doc string, resources map[string]string) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	var section, pipeline string
	record := func(p string) {
		if out[p] == nil {
			out[p] = map[string]bool{}
		}
		out[p][section] = true
	}
	add := func() {
		var first string
		for cmd := range strings.FieldsFuncSeq(strings.ReplaceAll(pipeline, "$(", "|"), func(r rune) bool { return r == '|' }) {
			f := shellFields(cmd)
			// The rest of an exec runs in the container. With an & or ; in it, even quoted, it is not read.
			if i := slices.Index(f, "--"); i > 1 && f[1] == "exec" && !strings.ContainsAny(strings.Join(f[i:], ""), "&;") {
				f = f[:i]
			}
			if len(f) < 3 || f[0] != "kubectl" {
				continue
			}
			var args []string
			watch, all, unknown := false, false, false
			for i := 2; i < len(f); i++ {
				switch {
				case slices.Contains(valueFlags, f[i]):
					i++
				case slices.Contains([]string{"-w", "--watch", "--watch-only"}, f[i]):
					watch = true
				case f[i] == "--all":
					all = true
				case !strings.HasPrefix(f[i], "-"):
					args = append(args, f[i])
				case !strings.Contains(f[i], "=") && !slices.Contains(boolFlags, f[i]):
					unknown = true
				}
			}
			// A flag before the verb, a flag in neither list, a kind with its
			// group or a list of kinds is not read here.
			if unknown || strings.HasPrefix(f[1], "-") || len(args) > 0 && (strings.Contains(args[0], ".dra.voip") || strings.Contains(args[0], ",")) {
				record("unread: " + strings.Join(f, " "))
				continue
			}
			// Another command, such as describe, keeps its name, which is no
			// verb of the role, so the doc check fails on it.
			kind, verbs := first, slices.Clone(kubectlVerbs[f[1]])
			if verbs == nil {
				verbs = []string{f[1]}
			}
			if len(args) > 0 {
				kind, _, _ = strings.Cut(args[0], "/")
			}
			if m := manifestKind.FindStringSubmatch(pipeline); m != nil && slices.Contains(f, "-") {
				kind = m[1]
			}
			first = cmp.Or(first, kind)
			named := len(args) > 1 || len(args) == 1 && strings.Contains(args[0], "/")
			if f[1] == "get" && !named {
				verbs = []string{"list"}
			}
			if watch {
				verbs = append(verbs, "watch")
			}
			if all {
				verbs = append(verbs, "list")
			}
			if res := resources[strings.ToLower(kind)]; res != "" {
				for _, v := range verbs {
					record("dra.voip/" + res + " " + v)
				}
			}
		}
		pipeline = ""
	}
	// A code span may go on over the paragraph's next lines.
	var paragraph string
	spans := func() {
		for _, m := range inlineKubectl.FindAllStringSubmatch(paragraph, -1) {
			pipeline = m[1]
			add()
		}
		paragraph = ""
	}
	indent, block, heredoc := -1, false, false
	for line := range strings.Lines(doc) {
		trimmed := strings.TrimSpace(line)
		switch {
		case heredoc:
			heredoc = trimmed != "EOF"
		case strings.HasPrefix(line, "## "):
			spans()
			section = strings.ReplaceAll(strings.ToLower(trimmed[3:]), " ", "-")
			continue
		case strings.HasPrefix(trimmed, "```"):
			spans()
			add()
			indent, block = -1, !block
			continue
		case !block && trimmed == "":
			spans()
			continue
		case !block:
			paragraph += line
			continue
		case indent < 0 || len(line)-len(strings.TrimLeft(line, " ")) <= indent:
			add()
			indent = len(line) - len(strings.TrimLeft(line, " "))
		}
		heredoc = heredoc || strings.Contains(line, "<<EOF")
		pipeline += line
	}
	spans()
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
	resources := map[string]string{"relay": "relays", "relays": "relays", "controlterm": "controlterms", "controlterms": "controlterms",
		"relaydrain": "relaydrains", "relaydrains": "relaydrains"}
	for _, tc := range []struct{ name, doc, want string }{
		{"get by name", "## A b\n```\nkubectl get controlterm kamailio-0 -o jsonpath='{.spec.term} {.x}'\n```\n", "dra.voip/controlterms get a-b"},
		{"list", "## A\n```\nkubectl get relays -n <ns> -o json |\n  jq -r '.items[] | .metadata.name'\n```\n", "dra.voip/relays list a"},
		{"inline delete", "## A\nRun `kubectl delete relaydrain <request>` first.\n", "dra.voip/relaydrains delete a"},
		{"replace of a get", "## A\n```\nkubectl get controlterm x -o json |\n  jq '.spec.recovery = {}' |\n  kubectl replace -f -\n```\n",
			"dra.voip/controlterms get a,dra.voip/controlterms update a"},
		{"heredoc", "## A\n```\nkubectl create -f - <<EOF\nkind: RelayDrain\nspec:\n  requester: \"$(kubectl auth whoami)\"\nEOF\n```\n", "dra.voip/relaydrains create a"},
		{"jq manifest", "## A\n```\nkubectl get configmap c -o json |\n  jq '{kind: \"Relay\"}' |\n  kubectl create -f -\n```\n", "dra.voip/relays create a"},
		{"patch and edit", "## A\n```\nkubectl patch relay r --type merge -p '{}'\nkubectl edit relaydrain d\nkubectl get pods -A\n```\n",
			"dra.voip/relaydrains get a,dra.voip/relaydrains patch a,dra.voip/relays get a,dra.voip/relays patch a"},
		{"command substitution", "## A\n```\necho $(kubectl get relaydrain r -o name)\n```\n", "dra.voip/relaydrains get a"},
		{"quoted jsonpath", "## A\n```\nkubectl get relaydrains -o jsonpath='{.items[*]} {.x}'\nkubectl get controlterms -o jsonpath=\"{.items[*]} {.x}\"\n```\n",
			"dra.voip/controlterms list a,dra.voip/relaydrains list a"},
		{"wrapped code span", "## A\nRun `kubectl\ndelete relaydrain <request>` first.\n## B\n", "dra.voip/relaydrains delete a"},
		{"code block ends a paragraph", "## A\nNot `kubectl\n```\nkubectl get relays\n```\ndelete relaydrain r`.\n", "dra.voip/relays list a"},
		{"label and annotate", "## A\n```\nkubectl label controlterm c x=y\nkubectl annotate relays r x=y --overwrite\n```\n",
			"dra.voip/controlterms get a,dra.voip/controlterms patch a,dra.voip/relays get a,dra.voip/relays patch a"},
		{"blank line ends a paragraph", "## A\nNot `kubectl get relays\n\nRun `kubectl delete relaydrain r`.\n", "dra.voip/relaydrains delete a"},
		{"span ends at a blank line", "## A\nNot `kubectl\n\ndelete relaydrain r`. Run `kubectl get relays`.\n", "dra.voip/relays list a"},
		{"--namespace", "## A\n```\nkubectl get relays --namespace ns\n```\n", "dra.voip/relays list a"},
		{"--for", "## A\n```\nkubectl wait --for condition=Done relaydrain/r\n```\n", "dra.voip/relaydrains wait a"},
		{"--selector", "## A\n```\nkubectl get relays --selector app=x\n```\n", "dra.voip/relays list a"},
		{"--type", "## A\n```\nkubectl patch --type merge relay r\n```\n", "dra.voip/relays get a,dra.voip/relays patch a"},
		{"-p", "## A\n```\nkubectl patch -p '{}' relay r\n```\n", "dra.voip/relays get a,dra.voip/relays patch a"},
		{"kind with its group", "## A\n```\nkubectl get relays.dra.voip\n```\n", "unread: kubectl get relays.dra.voip a"},
		{"list of kinds", "## A\n```\nkubectl get relays,relaydrains\n```\n", "unread: kubectl get relays,relaydrains a"},
		{"flag in neither list", "## A\n```\nkubectl get --output name relays\n```\n", "unread: kubectl get --output name relays a"},
		{"flag before the verb", "## A\n```\nkubectl -n ns get relays\n```\n", "unread: kubectl -n ns get relays a"},
		{"delete --all", "## A\n```\nkubectl delete relaydrains --all\n```\n", "dra.voip/relaydrains delete a,dra.voip/relaydrains list a"},
		{"watch", "## A\n```\nkubectl get relays -w\nkubectl get relaydrain/r --watch-only\nkubectl get controlterms --watch\n```\n",
			"dra.voip/controlterms list a,dra.voip/controlterms watch a,dra.voip/relaydrains get a,dra.voip/relaydrains watch a," +
				"dra.voip/relays list a,dra.voip/relays watch a"},
		{"exec", "## A\n```\nkubectl exec -n ns deploy/x -c y -- cmd --flag relays\n```\n", ""},
		{"get --", "## A\n```\nkubectl get -- relays\n```\n", "unread: kubectl get -- relays a"},
		{"delete --", "## A\n```\nkubectl delete -- relaydrain r\n```\n", "unread: kubectl delete -- relaydrain r a"},
		{"exec, then &&", "## A\n```\nkubectl exec deploy/x -- cmd && kubectl delete relaydrain r\n```\n",
			"unread: kubectl exec deploy/x -- cmd && kubectl delete relaydrain r a"},
		{"exec, then ;", "## A\n```\nkubectl exec deploy/x -- cmd; kubectl delete relaydrain r\n```\n",
			"unread: kubectl exec deploy/x -- cmd; kubectl delete relaydrain r a"},
		{"other commands", "## A\n```\nkubectl describe relay r\nkubectl wait --for=condition=Done relaydrain/r\nkubectl logs deploy/x\n```\n",
			"dra.voip/relaydrains wait a,dra.voip/relays describe a"},
	} {
		var got []string
		for p, sections := range docPerms(tc.doc, resources) {
			for s := range sections {
				got = append(got, p+" "+s)
			}
		}
		slices.Sort(got)
		if s := strings.Join(got, ","); s != tc.want {
			t.Errorf("%s: docPerms = %q, want %q", tc.name, s, tc.want)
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
		if cmd, ok := strings.CutPrefix(p, "unread: "); ok {
			t.Errorf("operations.md has %s in %q, which the check cannot read", cmd, slices.Sorted(maps.Keys(got[p])))
			continue
		}
		if !rows[p] {
			t.Errorf("operations.md needs %s in %q, and no doc: row of helmtest.AdminUses names it", p, slices.Sorted(maps.Keys(got[p])))
		}
	}
}
