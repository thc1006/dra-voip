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

package runjson

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
)

var (
	purposes     = []string{"smoke", "calibration", "baseline", "robustness", "formal"}
	environments = []string{"g0a-podman", "g0a-docker", "g0b", "lab", "kind"}
)

// enums maps each enum type to its values.
var enums = map[reflect.Type][]string{
	reflect.TypeFor[Purpose]():     purposes,
	reflect.TypeFor[Environment](): environments,
}

// reasonCategories classify reasons. The first seven say why a judgment
// was voided, an injection had no effect or a run did not start;
// execution, maintenance and content give every other reason the same
// format.
var reasonCategories = []string{
	"derivation", "environment-assumption", "sample-tolerance", "acceptance-limit",
	"observation-requirement", "declared-limit", "precondition",
	"execution", "maintenance", "content",
}

// timePattern is RFC 3339 in UTC ending in Z, with at most nanoseconds;
// the decoder alone also takes offsets and more digits. Each field is held
// to its range, so that a schema reader that does not assert the date-time
// format still refuses month 13; only the length of a month is left to it.
var timePattern = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01])` +
	`T([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9](\.[0-9]{1,9})?Z$`)

// formats maps each string type with a fixed format to its pattern.
var formats = map[reflect.Type]*regexp.Regexp{
	reflect.TypeFor[RunID]():          regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{4}$`),
	reflect.TypeFor[SHA256]():         regexp.MustCompile(`^[0-9a-f]{64}$`),
	reflect.TypeFor[Commit]():         regexp.MustCompile(`^[0-9a-f]{64}$`),
	reflect.TypeFor[UpstreamCommit](): regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`),
	reflect.TypeFor[ImageID]():        regexp.MustCompile(`^sha256:[0-9a-f]{64}$`),
	reflect.TypeFor[ID]():             regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`),
	reflect.TypeFor[Reason](): regexp.MustCompile(
		`^(` + strings.Join(reasonCategories, "|") + `)/[a-z0-9][a-z0-9-]*: \S.*$`),
}

// checker collects the rules a run breaks.
type checker struct{ errs []error }

func (c *checker) add(path, format string, args ...any) {
	c.errs = append(c.errs, &fieldError{path, fmt.Sprintf(format, args...)})
}

// Validate reports every rule r breaks, each error starting with its JSON
// path.
func (r Run) Validate() error {
	c := &checker{}
	c.value("", reflect.ValueOf(r), false)
	if r.SchemaVersion != SchemaVersion {
		c.add("schemaVersion", "is %d, want %d", r.SchemaVersion, SchemaVersion)
	}
	c.identity(&r)
	return errors.Join(c.errs...)
}

// value checks the times, enums and formats in v and below it.
func (c *checker) value(path string, v reflect.Value, optional bool) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			c.value(path, v.Elem(), false)
		}
	case reflect.Slice:
		for i := range v.Len() {
			c.value(index(path, i), v.Index(i), false)
		}
	case reflect.Struct:
		if t, ok := v.Interface().(time.Time); ok {
			switch {
			case t.IsZero():
				if !optional {
					c.add(path, "is required")
				}
			case t.Location() != time.UTC:
				c.add(path, "must be in UTC and end in Z, not %s", t.Format("-07:00"))
			}
			return
		}
		for f := range v.Type().Fields() {
			name, opt := jsonField(f)
			c.value(join(path, name), v.FieldByIndex(f.Index), opt)
		}
	case reflect.String:
		s := v.String()
		re, isFormat := formats[v.Type()]
		values, isEnum := enums[v.Type()]
		switch {
		case s == "":
			if !optional && (isFormat || isEnum) {
				c.add(path, "is required")
			}
		case isFormat && !re.MatchString(s):
			c.add(path, "%q does not match %s", s, re)
		case isEnum && !slices.Contains(values, s):
			c.add(path, "%q is not one of %s", s, strings.Join(values, ", "))
		}
	}
}

// g0 reports whether r ran in a G0 environment.
func (r *Run) g0() bool {
	return r.Environment == "g0a-podman" || r.Environment == "g0a-docker" || r.Environment == "g0b"
}

func (c *checker) identity(r *Run) {
	switch {
	case r.Purpose == "formal" && r.g0():
		// G0 results are baseline evidence and set no case verdict.
		c.add("environment", "a formal run is not in a G0 environment")
	case r.Purpose == "robustness" && r.Environment != "g0b":
		c.add("environment", "robustness runs are only in g0b")
	case !r.g0() && (r.Purpose == "baseline" || r.Purpose == "calibration"):
		c.add("purpose", "%s runs are G0 work, not for %s", r.Purpose, r.Environment)
	}
	if r.Purpose == "calibration" || r.Purpose == "smoke" {
		if r.Attempt < 1 {
			c.add("attempt", "is %d, want at least 1", r.Attempt)
		}
	} else if r.Attempt < 1 || r.Attempt > 3 {
		c.add("attempt", "is %d, want 1 to 3", r.Attempt)
	}
	if r.End.Before(r.Start) {
		c.add("end", "is before start")
	}
	// The ID is made first: G0b then waits for the clocks before it starts.
	if at := r.Start.UTC().Format("20060102T150405Z"); formats[reflect.TypeFor[RunID]()].MatchString(string(r.RunID)) && string(r.RunID[:16]) > at {
		c.add("runID", "is later than the start time, %s", at)
	}
}
