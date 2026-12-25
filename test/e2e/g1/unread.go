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

package g1

import (
	"maps"
	"slices"
)

// Unread are the files of a run that its judge could not read, or not to
// their end, by name, with why.
type Unread map[string]error

// Note keeps err, from reading the file name; a nil err keeps nothing.
func (u Unread) Note(name string, err error) {
	if err != nil {
		u[name] = err
	}
}

// Files are the files that an observation is judged from. Without one of
// Needs it is void. Without one of Reads it cannot hold, but a fail stays,
// since the others show the violation.
type Files struct{ Needs, Reads []string }

// Judge returns obs, each as the files it is judged from in table let it
// be: unchanged if all of them were read. An observation that table lacks
// needs every file.
func (u Unread) Judge(table map[string]Files, obs ...Observation) []Observation {
	var out []Observation
	for _, o := range obs {
		files, ok := table[o.Kind]
		if !ok {
			files.Needs = slices.Sorted(maps.Keys(u))
		}
		lacks := func(name string) bool { return u[name] != nil }
		if !slices.ContainsFunc(slices.Concat(files.Needs, files.Reads), lacks) {
			out = append(out, o)
			continue
		}
		c := check{kind: o.Kind}
		if !slices.ContainsFunc(files.Needs, lacks) {
			switch o.Result {
			case "fail":
				c.fails = o.Reasons
			case "void":
				c.void = o.Reasons
			}
		}
		for _, name := range slices.Concat(files.Needs, files.Reads) {
			if err := u[name]; err != nil {
				c.voidf("observation-requirement", "%s: %v", name, err)
			}
		}
		out = append(out, c.done(o.Evidence...))
	}
	return out
}
