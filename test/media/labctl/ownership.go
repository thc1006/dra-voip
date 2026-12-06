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
	"context"
	"fmt"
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
// build's inventory; files carry nothing, so the inventory alone
// decides.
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
	// A loaded lab table is never owned without checks of its listing.
	if f.Table.Present {
		v.Foreign = append(v.Foreign, "table "+tableName+" is loaded")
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
