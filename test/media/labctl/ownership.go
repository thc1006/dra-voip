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

package labctl

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// Verdict sorts found resources by whose they are. Anything in Foreign,
// Unknown or Consumers stops up and down before they change anything.
type Verdict struct {
	Owned                       []Resource
	Foreign, Unknown, Consumers []string
}

// tableName is the Resource name of the lab table.
const tableName = "bridge dravoip_lab"

// Classify decides which found resources belong to the builds of s. A
// domain or network must carry the build in its metadata and be in that
// build's inventory; the table, the injection point and files carry
// nothing, so the inventory alone decides, with the table's listing as
// recorded when it was loaded. Other domains that use lab resources are
// Consumers. It fails if the host holds a lab resource, by fixed name or
// inventory, that f lacks.
func Classify(ctx context.Context, e Env, f Found, s State) (Verdict, error) {
	v := Verdict{Unknown: slices.Clone(f.Unknown)}
	var builds []*Attempt
	for _, a := range []*Attempt{s.Current, s.Pending} {
		if a != nil {
			builds = append(builds, a)
		}
	}
	byBuild := func(id string) *Attempt {
		i := slices.IndexFunc(builds, func(a *Attempt) bool { return a.StateFile.BuildID == id })
		if i < 0 {
			return nil
		}
		return builds[i]
	}
	// meta judges a domain or network by its metadata and inventory.
	meta := func(kind, name string, m lab.LabMeta, metaErr string, ok func(Resource) bool) {
		a := byBuild(m.Build)
		r, recorded := recordOf(a, kind, name)
		switch {
		case metaErr != "":
			v.Foreign = append(v.Foreign, fmt.Sprintf("%s %s: %s", kind, name, metaErr))
		case a == nil:
			v.Foreign = append(v.Foreign, fmt.Sprintf("%s %s is of build %s, which %s does not hold", kind, name, m.Build, e.StateDir))
		case !recorded:
			v.Foreign = append(v.Foreign, fmt.Sprintf("%s %s is not in the inventory of build %s", kind, name, m.Build))
		case !ok(r):
			v.Foreign = append(v.Foreign, fmt.Sprintf("%s %s does not match its record %v", kind, name, r.Detail))
		default:
			v.Owned = append(v.Owned, r)
		}
	}
	for _, d := range f.Domains {
		vm := strings.TrimPrefix(d.Name, lab.DomainPrefix)
		meta(KindDomain, d.Name, d.Meta, d.MetaErr, func(r Resource) bool {
			return d.Meta.VM == vm && detailIs(r, "uuid", d.UUID)
		})
	}
	for _, n := range f.Networks {
		meta(KindNetwork, n.Name, n.Meta, n.MetaErr, func(r Resource) bool {
			return detailIs(r, "uuid", n.UUID) && detailIs(r, "bridge", n.Bridge)
		})
	}
	if f.Table.Present {
		classifyTable(e, f.Table, builds, &v)
	}
	if f.Injector {
		if r, ok := recordIn(builds, KindInjector, lab.InjectorNetns); ok {
			v.Owned = append(v.Owned, r)
		} else {
			v.Foreign = append(v.Foreign, fmt.Sprintf("injection point %s is in no inventory of %s", lab.InjectorNetns, e.StateDir))
		}
	}
	for _, ff := range f.Files {
		kind, name := KindFile, ff.Path
		if ff.Mode.IsDir() {
			kind = KindDir
		} else if _, name = imageFile(e.Lab, ff.Path); name == "" {
			v.Foreign = append(v.Foreign, ff.Path+" is no lab file")
			continue
		}
		r, ok := recordIn(builds, kind, name)
		if !ok {
			v.Foreign = append(v.Foreign, fmt.Sprintf("%s %s is in no inventory of %s", kind, ff.Path, e.StateDir))
			continue
		}
		r.Name = ff.Path
		v.Owned = append(v.Owned, r)
	}
	classifyConsumers(ctx, e, f.others, &v)
	here, err := present(ctx, e, expected(e.Lab, s))
	if err != nil {
		return Verdict{}, err
	}
	if m := missed(f, here); len(m) > 0 {
		return Verdict{}, fmt.Errorf("on the host, yet not found: %s", strings.Join(m, ", "))
	}
	return v, nil
}

// recordOf returns the resource of a that has kind and name and is not yet
// removed.
func recordOf(a *Attempt, kind, name string) (Resource, bool) {
	if a == nil {
		return Resource{}, false
	}
	i := slices.IndexFunc(a.Inventory.Resources, func(r Resource) bool {
		return r.Kind == kind && r.Name == name && r.Step != StepRemoved
	})
	if i < 0 {
		return Resource{}, false
	}
	return a.Inventory.Resources[i], true
}

// recordIn is recordOf in the first of builds that has the resource.
func recordIn(builds []*Attempt, kind, name string) (Resource, bool) {
	for _, a := range builds {
		if r, ok := recordOf(a, kind, name); ok {
			return r, true
		}
	}
	return Resource{}, false
}

// detailIs reports whether r records value under key. A created record
// must hold the key; an intent may not have it yet.
func detailIs(r Resource, key, value string) bool {
	got, ok := r.Detail[key]
	if !ok {
		return r.Step == StepIntent
	}
	return got == value
}

// classifyTable judges the lab table. A table recorded as created must
// list as it did when loaded. One recorded only as intent, as when nft -f
// took effect but its answer was lost, is the build's only if the host had
// no lab table before the build and the listing is one the lab loads.
func classifyTable(e Env, t FoundTable, builds []*Attempt, v *Verdict) {
	for _, a := range builds {
		r, ok := recordOf(a, KindTable, tableName)
		if !ok {
			continue
		}
		if r.Step == StepCreated {
			if r.Detail["sha256"] != t.StatelessSHA256 {
				v.Foreign = append(v.Foreign, fmt.Sprintf("table %s lists with SHA-256 %s, not %s as loaded", tableName, t.StatelessSHA256, r.Detail["sha256"]))
				return
			}
			v.Owned = append(v.Owned, r)
			return
		}
		before, err := os.ReadFile(filepath.Join(a.dir(), "host", "tables-before-prereq.txt"))
		if err != nil {
			v.Unknown = append(v.Unknown, fmt.Sprintf("table %s: baseline of build %s: %v", tableName, a.StateFile.BuildID, err))
			return
		}
		tables, err := tableLines(before)
		switch {
		case err != nil:
			v.Unknown = append(v.Unknown, fmt.Sprintf("table %s: baseline of build %s: %v", tableName, a.StateFile.BuildID, err))
		case slices.Contains(tables, labTable):
			v.Foreign = append(v.Foreign, fmt.Sprintf("table %s was there before build %s", tableName, a.StateFile.BuildID))
		default:
			if err := checkTableListing(string(t.listing), labTaps(e.Lab)); err != nil {
				v.Foreign = append(v.Foreign, fmt.Sprintf("table %s is not one the lab loads: %v", tableName, err))
			} else {
				v.Owned = append(v.Owned, r)
			}
		}
		return
	}
	v.Foreign = append(v.Foreign, fmt.Sprintf("table %s is in no inventory of %s", tableName, e.StateDir))
}

// labTaps are the taps the lab table may name: lm-<vm> of each VM.
func labTaps(l lab.Lab) []string {
	var taps []string
	for _, vm := range l.Names() {
		taps = append(taps, lab.MediaTap(vm))
	}
	return taps
}

// checkTableListing passes an nft listing of the lab table only if
// LintTable does, it has exactly the chains pre, hooked to prerouting, and
// post, hooked to postrouting, and maybe spoof, hooked to prerouting, and
// pre holds the dravoip:probe rule. LintTable alone passes an empty table
// or an extra chain.
func checkTableListing(listing string, taps []string) error {
	if err := lab.LintTable(listing, taps); err != nil {
		return err
	}
	hooks := map[string]string{}
	probe := map[string]bool{}
	var chain string
	depth := 0
	for _, stmt := range nftStatements(listing) {
		switch {
		case stmt[0] == "{":
			depth++
		case stmt[0] == "}":
			depth--
		case depth == 1 && len(stmt) == 2 && stmt[0] == "chain":
			chain = stmt[1]
			hooks[chain] = ""
		case depth == 2 && len(stmt) > 3 && slices.Equal(stmt[:3], []string{"type", "filter", "hook"}):
			hooks[chain] = stmt[3]
		case depth == 2 && slices.Contains(stmt, `"dravoip:probe"`):
			probe[chain] = true
		}
	}
	want := map[string]string{"pre": "prerouting", "post": "postrouting"}
	if _, ok := hooks["spoof"]; ok {
		want["spoof"] = "prerouting"
	}
	if !maps.Equal(hooks, want) {
		return fmt.Errorf("chains and hooks %v, want %v", hooks, want)
	}
	if !probe["pre"] {
		return errors.New(`chain pre has no comment "dravoip:probe" rule`)
	}
	return nil
}

// nftStatements splits nft text into statements of words, with { and }
// statements of their own. Quoted strings stay whole, and # starts a
// comment.
func nftStatements(text string) [][]string {
	var out [][]string
	var cur []string
	end := func() {
		if len(cur) > 0 {
			out = append(out, cur)
			cur = nil
		}
	}
	for i := 0; i < len(text); {
		switch text[i] {
		case '"':
			j := strings.IndexByte(text[i+1:], '"') + i + 2
			if j < i+2 {
				j = len(text)
			}
			cur = append(cur, text[i:j])
			i = j
		case '#':
			for i < len(text) && text[i] != '\n' {
				i++
			}
		case '{', '}':
			end()
			out = append(out, []string{text[i : i+1]})
			i++
		case ';', '\n':
			end()
			i++
		case ' ', '\t', '\r':
			i++
		default:
			j := i
			for j < len(text) && !strings.ContainsRune(" \t\r\n{};\"#", rune(text[j])) {
				j++
			}
			cur = append(cur, text[i:j])
			i = j
		}
	}
	end()
	return out
}

// uses returns the first lab resource that domain XML x uses, or "": an
// attribute or text anywhere in it that holds a path in the image
// directory or names a lab network or bridge. That covers disks and their
// backing chains, kernels, filesystems, serial logs, direct NICs and
// QEMU command line arguments. A disk from a storage pool is an error,
// as its path is not in the XML; a path that reaches the image directory
// through a symlink is not seen.
func (e Env) uses(x []byte) (string, error) {
	var names []string
	for _, n := range e.Lab.Networks() {
		names = append(names, n.Name, n.Bridge)
	}
	hit := func(v string) bool {
		c := filepath.Clean(v)
		return strings.Contains(v, lab.ImageDir+"/") || strings.HasPrefix(v, "/") && (c == lab.ImageDir || strings.HasPrefix(c, lab.ImageDir+"/")) ||
			slices.Contains(names, v)
	}
	dec := xml.NewDecoder(bytes.NewReader(x))
	seen := false
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) && seen {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("domain XML: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			seen = true
			for _, a := range t.Attr {
				if t.Name.Local == "disk" && a.Name.Local == "type" && a.Value == "volume" {
					return "", errors.New("domain XML: a disk from a storage pool, whose path it does not show")
				}
				if hit(a.Value) {
					return a.Value, nil
				}
			}
		case xml.CharData:
			if v := strings.TrimSpace(string(t)); v != "" && hit(v) {
				return v, nil
			}
		}
	}
}

// classifyConsumers puts each other domain whose live or inactive XML uses
// the image directory, a lab network or a lab bridge into v.Consumers.
// The XML is read only here and kept nowhere.
func classifyConsumers(ctx context.Context, e Env, others []string, v *Verdict) {
	for _, name := range others {
		for _, args := range [][]string{{"dumpxml", name}, {"dumpxml", "--inactive", name}} {
			out, err := e.virsh(ctx, args...)
			var u string
			if err == nil {
				u, err = e.uses(out)
			}
			if err != nil {
				v.Unknown = append(v.Unknown, fmt.Sprintf("domain %s: %v", name, err))
				break
			}
			if u != "" {
				v.Consumers = append(v.Consumers, fmt.Sprintf("domain %s uses %s", name, u))
				break
			}
		}
	}
}

// expected returns every lab resource that may be on the host: the fixed
// names of l and whatever the inventories of s record. It does not use
// Discover, so what Discover misses is still looked for.
func expected(l lab.Lab, s State) []Resource {
	var rs []Resource
	add := func(kind, name string) {
		if !slices.ContainsFunc(rs, func(r Resource) bool { return r.Kind == kind && r.Name == name }) {
			rs = append(rs, Resource{Kind: kind, Name: name})
		}
	}
	for _, vm := range l.Names() {
		add(KindDomain, lab.DomainName(vm))
		for _, p := range []string{lab.DiskPath(vm), lab.SeedPath(vm), lab.SerialPath(vm)} {
			add(KindFile, p)
		}
	}
	for _, n := range l.Networks() {
		add(KindNetwork, n.Name)
	}
	add(KindTable, tableName)
	add(KindInjector, lab.InjectorNetns)
	add(KindDir, lab.ImageDir)
	add(KindDir, lab.ImageDir+"/boot")
	for _, a := range []*Attempt{s.Current, s.Pending} {
		if a != nil {
			for _, r := range a.Inventory.Resources {
				add(r.Kind, r.Name)
			}
		}
	}
	return rs
}

// present asks the host directly which of rs are there. A failed query is
// an error, never absent.
func present(ctx context.Context, e Env, rs []Resource) ([]Resource, error) {
	domains, err := e.virshList(ctx, "list", "--all", "--name")
	if err != nil {
		return nil, err
	}
	networks, err := e.virshList(ctx, "net-list", "--all", "--name")
	if err != nil {
		return nil, err
	}
	out, err := e.sudo(ctx, "nft", "list", "tables")
	if err != nil {
		return nil, err
	}
	tables, err := tableLines(out)
	if err != nil {
		return nil, err
	}
	var here []Resource
	for _, r := range rs {
		var there bool
		switch r.Kind {
		case KindDomain:
			there = slices.Contains(domains, r.Name)
		case KindNetwork:
			there = slices.Contains(networks, r.Name)
		case KindTable:
			there = slices.Contains(tables, "table "+r.Name)
		case KindInjector:
			if there, err = injectorHere(); err != nil {
				return nil, err
			}
		default:
			_, err := lstat(r.Name)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			there = err == nil
		}
		if there {
			here = append(here, r)
		}
	}
	return here, nil
}

// missed returns the resources of here that f neither found nor left
// unknown.
func missed(f Found, here []Resource) []string {
	var out []string
	for _, r := range here {
		var found bool
		switch r.Kind {
		case KindDomain:
			found = slices.ContainsFunc(f.Domains, func(d FoundDomain) bool { return d.Name == r.Name })
		case KindNetwork:
			found = slices.ContainsFunc(f.Networks, func(n FoundNetwork) bool { return n.Name == r.Name })
		case KindTable:
			found = f.Table.Present
		case KindInjector:
			found = f.Injector
		default:
			found = slices.ContainsFunc(f.Files, func(ff FoundFile) bool { return ff.Path == r.Name })
		}
		if !found && !slices.ContainsFunc(f.Unknown, func(u string) bool { return strings.Contains(u, r.Name) }) {
			out = append(out, r.Kind+" "+r.Name)
		}
	}
	return out
}
