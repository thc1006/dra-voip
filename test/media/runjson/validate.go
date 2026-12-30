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
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	purposes      = []string{"smoke", "calibration", "baseline", "check", "robustness", "formal"}
	roles         = []string{"formal", "diagnostic"}
	environments  = []string{"g0a-podman", "g0a-docker", "g0b", "lab", "kind"}
	verdictValues = []string{"PASS", "FAIL", "BLOCKED", "INVALID"}
	causes        = []string{"unknown", "project", "upstream", "environment"}
	declared      = []string{"pass", "negative", "fail", "void", "injection-invalid", "condition"}
	// A run whose kernel was tainted or whose bridge netfilter changed is
	// not run again, so neither has a category.
	rerunCategories = []string{"void-or-invalid", "environment", "maintenance", "t8-pause"}
	seedControls    = []string{"test-order", "call-start-jitter", "tone-phase", "inventory"}
	portComponents  = []string{"rtp", "rtcp"}
	kernelRoles     = []string{"g0a-host", "ci-runner", "lab-host", "vm"}
	cfgReadAts      = []string{"start", "end"}
	cfgSources      = []string{"rpc", "config"}
	stopSignals     = []string{"SIGINT", "SIGTERM", "none"}
	legs            = []string{"senderToRelay", "relayToReceiver"}
	// pre-block is T5's rule loaded before the call; it is not an injection.
	confBackends   = []string{"PJMEDIA_CONF_SWITCH_BOARD_BACKEND", "PJMEDIA_CONF_SERIAL_BRIDGE_BACKEND", "PJMEDIA_CONF_PARALLEL_BRIDGE_BACKEND"}
	injectionKinds = []string{"port-block", "stop-relay", "pre-block", "unblock", "half-block", "pause", "forged-rtp", "replayed-srtp", "wrong-key-srtp", "foreign-rtp", "node-restart", "api-write"}
	fileKinds      = []string{
		// Media.
		"wav", "tone", "pcap", "analysis", "pjsua-log", "pjsua-stdout", "wav-poll", "wrapper-log",
		"tcpdump-stderr", "promisc", "link-stats", "filter-validation", "container-log",
		"container-events", "container-state", "nft-counters", "ng-query", "observer-readings",
		"kamailio-cfg", "g0a-bridge-netfilter", "call-params", "ip-counters", "tcpdump-exit", "harness-log",
		"image-ids", "exit-status", "pjsua-stderr", "kamailio-check",
		// Clocks.
		"clock-probes", "chronyd-log", "chrony-tracking", "chrony-sources", "chrony-sourcestats",
		"domain-events",
		// Build.
		"sbom",
		// Lab.
		"steal-time", "netem-calibration", "tc-qdisc", "nft-ruleset", "bridge-netfilter",
		"boot-check", "maintenance-events", "maintenance-monitor", "kernel-log", "kernel-state", "lab-record",
		// API and driver cases, which G0 does not have.
		"api-snapshot", "state-db", "cdi-spec", "component-log",
		// The gate's fault cases: faults.json and fault-hits.log.
		"fault-config", "fault-hits",
	}
)

// enums maps each enum type to its values.
var enums = map[reflect.Type][]string{
	reflect.TypeFor[Purpose]():       purposes,
	reflect.TypeFor[Role]():          roles,
	reflect.TypeFor[Environment]():   environments,
	reflect.TypeFor[VerdictValue]():  verdictValues,
	reflect.TypeFor[Cause]():         causes,
	reflect.TypeFor[Declared]():      declared,
	reflect.TypeFor[RerunCategory](): rerunCategories,
	reflect.TypeFor[SeedControl]():   seedControls,
	reflect.TypeFor[PortComponent](): portComponents,
	reflect.TypeFor[FileKind]():      fileKinds,
	reflect.TypeFor[KernelRole]():    kernelRoles,
	reflect.TypeFor[CfgReadAt]():     cfgReadAts,
	reflect.TypeFor[CfgSource]():     cfgSources,
	reflect.TypeFor[StopSignal]():    stopSignals,
	reflect.TypeFor[Leg]():           legs,
	reflect.TypeFor[InjectionKind](): injectionKinds,
	reflect.TypeFor[ConfBackend]():   confBackends,
	reflect.TypeFor[DeliveryNote]():  {"may-not-be-delivered"},
	reflect.TypeFor[CaptureExpect](): {"carrier", "idle", "ng-backend", "relay-vm"},
	reflect.TypeFor[WitnessSource](): {"kamailio"},
	reflect.TypeFor[MarkerSide]():    {"before", "after"},

	// Judgments.
	reflect.TypeFor[JudgmentKind]():   judgmentKinds,
	reflect.TypeFor[JudgmentResult](): {"holds", "fail", "void", "injection-invalid"},

	// Lab state.
	reflect.TypeFor[MaintenanceSource](): maintenanceSources,
	reflect.TypeFor[MonitorEnd]():        {"stopped", "failed-to-start", "exited-early", "lost"},
	reflect.TypeFor[G0aNetns]():          {"rootless-netns", "host"},

	reflect.TypeFor[JBOutcome](): {"pass", "fail", "undetermined", "invalid"},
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

// compactTime is a time in UTC to the second without separators, each
// field held to its range as in timePattern.
const compactTime = `[0-9]{4}(0[1-9]|1[0-2])(0[1-9]|[12][0-9]|3[01])T([01][0-9]|2[0-3])[0-5][0-9][0-5][0-9]Z`

// formats maps each string type with a fixed format to its pattern.
var formats = map[reflect.Type]*regexp.Regexp{
	reflect.TypeFor[RunID]():          regexp.MustCompile(`^` + compactTime + `-[0-9a-f]{4}$`),
	reflect.TypeFor[SHA256]():         regexp.MustCompile(`^[0-9a-f]{64}$`),
	reflect.TypeFor[Commit]():         regexp.MustCompile(`^[0-9a-f]{64}$`),
	reflect.TypeFor[UpstreamCommit](): regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`),
	reflect.TypeFor[ImageID]():        regexp.MustCompile(`^sha256:[0-9a-f]{64}$`),
	reflect.TypeFor[ID]():             regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`),
	reflect.TypeFor[RelPath]():        regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*(/[a-z0-9][a-z0-9._-]*)*$`),
	reflect.TypeFor[Variant]():        regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`),
	reflect.TypeFor[Name]():           regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`),
	reflect.TypeFor[SnapshotTime]():   regexp.MustCompile(`^` + compactTime + `$`),
	reflect.TypeFor[LinkType]():       regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`),
	reflect.TypeFor[PinnedRef]():      regexp.MustCompile(`^[a-z0-9][a-z0-9./:_-]*@sha256:[0-9a-f]{64}$`),
	reflect.TypeFor[Reason](): regexp.MustCompile(
		`^(` + strings.Join(reasonCategories, "|") + `)/[a-z0-9][a-z0-9-]*: [!-~][ -~]*$`),
}

// checker collects the rules a run breaks.
type checker struct {
	errs []error
	// kinds maps each file ID to its kind; fileRef fills it.
	kinds map[ID]FileKind
}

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
	c.notStarted(&r)
	c.results(&r)
	c.item(&r)
	c.reruns(&r)
	if r.JBDelay != nil && r.CaseID != "T2" {
		c.add("jbDelay", "is only for T2")
	}
	if r.heldBeforeLab() {
		// Every check but those of what the run would read from the lab.
		c.heldBeforeLab(&r)
		for _, check := range []func(*Run){c.inputs, c.files, c.processes, c.captures, c.captureHealth,
			c.directions, c.injections, c.judgments, c.g0aBridgeNetfilter} {
			check(&r)
		}
		return errors.Join(c.errs...)
	}
	c.inputs(&r)
	c.files(&r)
	c.processes(&r)
	c.images(&r)
	c.toolsAndKernels(&r)
	c.platform(&r)
	c.kamailio(&r)
	c.g2(&r)
	c.captures(&r)
	c.captureHealth(&r)
	c.directions(&r)
	c.captureIncomplete(&r)
	c.injections(&r)
	c.judgments(&r)
	c.clocks(&r)
	c.convergence(&r)
	c.lab(&r)
	c.bootBaseline(&r)
	c.maintenance(&r)
	c.monitors(&r)
	c.kernelState(&r)
	c.g0aBridgeNetfilter(&r)
	c.judgmentWindows(&r)
	c.monitorVoid(&r)
	c.judgmentRules(&r)
	c.derived(&r)
	return errors.Join(c.errs...)
}

// CheckFields reports each time, enum, format and string in v, a part of a
// run, that Validate refuses by itself. path is v's in the run.
func CheckFields(path string, v any) error {
	c := &checker{}
	c.value(path, reflect.ValueOf(v), false)
	return errors.Join(c.errs...)
}

// maxSafeInteger is 2^53-1, the largest integer that every double holds
// together with its neighbors (RFC 7493, section 2.2).
const maxSafeInteger = 1<<53 - 1

// value checks every time, enum, format and string in v and below it.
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
				// Decode gives time.UTC, so Encode must write only times in it.
				c.add(path, "is in zone %q, not time.UTC; call UTC() on it", t.Location())
			}
			return
		}
		// A container that has not finished has no FinishedAt: the runtime
		// reports the zero time, and such a value cannot be accepted.
		fin, ok := v.Interface().(FinishedAt)
		running := ok && !fin.Accepted
		for f := range v.Type().Fields() {
			name, opt := jsonField(f)
			c.value(join(path, name), v.FieldByIndex(f.Index), opt || running && name == "value")
		}
	case reflect.Map:
		keys := v.MapKeys()
		slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(a.String(), b.String()) })
		for _, k := range keys {
			if !utf8.ValidString(k.String()) {
				c.add(path, "has a key that is not valid UTF-8")
				continue
			}
			if r, ok := control(k.String(), false); ok {
				c.add(path, "has a key with %U, a control, format or separator character", r)
				continue
			}
			c.value(join(path, k.String()), v.MapIndex(k), false)
		}
	case reflect.Uint64:
		if v.Uint() > maxSafeInteger {
			c.add(path, "is %d, over 2^53-1, which readers that hold numbers as doubles round", v.Uint())
		}
	case reflect.Float64:
		if f := v.Float(); math.IsNaN(f) || math.IsInf(f, 0) {
			c.add(path, "is %v, which JSON cannot hold", f)
		}
	case reflect.String:
		s := v.String()
		if !utf8.ValidString(s) {
			c.add(path, "is not valid UTF-8")
			return
		}
		re, isFormat := formats[v.Type()]
		values, isEnum := enums[v.Type()]
		switch {
		case s == "":
			if !optional && (isFormat || isEnum) {
				c.add(path, "is required")
			}
		case isFormat && !re.MatchString(s):
			c.add(path, "%q does not match %s", s, re)
		case v.Type() == reflect.TypeFor[RunID]() || v.Type() == reflect.TypeFor[SnapshotTime]():
			// The pattern leaves the length of a month to this.
			if _, err := time.Parse("20060102T150405Z", s[:16]); err != nil {
				c.add(path, "%q is not a date: %v", s, err)
			}
		case isEnum && !slices.Contains(values, s):
			c.add(path, "%q is not one of %s", s, strings.Join(values, ", "))
		case !isFormat && !isEnum:
			if r, ok := control(s, v.Type() == reflect.TypeFor[Text]()); ok {
				c.add(path, "holds %U, a control, format or separator character", r)
			}
		}
	}
}

// controls are the Unicode categories that could break a line or hide or
// reorder text where run.json is shown.
var controls = []*unicode.RangeTable{unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp}

// control returns the first rune of s in controls. Text may hold line
// feeds and tabs.
func control(s string, text bool) (rune, bool) {
	for _, r := range s {
		if text && (r == '\n' || r == '\t') {
			continue
		}
		if unicode.In(r, controls...) {
			return r, true
		}
	}
	return 0, false
}

// Line makes s, such as an error's text, a string Validate takes: its
// lines joined by "; " and any other control character replaced by '?'.
func Line(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.In(r, controls...) {
			return '?'
		}
		return r
	}, strings.ReplaceAll(strings.TrimSpace(s), "\n", "; "))
}

// Valid reports whether r is a reference pinned by digest.
func (r PinnedRef) Valid() bool {
	return formats[reflect.TypeFor[PinnedRef]()].MatchString(string(r))
}

// itemPurpose is the purpose whose G0 items r may run: a check runs a
// baseline item.
func (r *Run) itemPurpose() Purpose {
	if r.Purpose == "check" {
		return "baseline"
	}
	return r.Purpose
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
	case r.Purpose == "check" && r.Environment != "g0b":
		c.add("environment", "check runs are only in g0b")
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
	if r.Purpose == "formal" {
		if r.PlanSHA256 == "" {
			c.add("planSHA256", "is required for a formal run")
		}
		if r.Series < 1 {
			c.add("series", "is %d, want at least 1", r.Series)
		}
		switch {
		case r.Role == "":
			c.add("role", "is required for a formal run")
		case r.Role == "diagnostic" && (r.Diagnoses < 1 || r.Diagnoses >= r.Series):
			c.add("diagnoses", "is %d, want an earlier series, 1 to %d", r.Diagnoses, r.Series-1)
		case r.Role != "diagnostic" && r.Diagnoses != 0:
			c.add("diagnoses", "is only for a diagnostic series")
		}
	} else {
		for _, f := range []struct {
			name string
			set  bool
		}{{"planSHA256", r.PlanSHA256 != ""}, {"series", r.Series != 0}, {"role", r.Role != ""}, {"diagnoses", r.Diagnoses != 0}} {
			if f.set {
				c.add(f.name, "is only for formal runs")
			}
		}
	}
	if r.End.Before(r.Start) {
		c.add("end", "is before start")
	}
	// The ID is made first: G0b then waits for the clocks before it starts.
	if at := r.Start.UTC().Format("20060102T150405Z"); formats[reflect.TypeFor[RunID]()].MatchString(string(r.RunID)) && string(r.RunID[:16]) > at {
		c.add("runID", "is later than the start time, %s", at)
	}
}

// notStarted checks that a run that did not start has nothing that
// starting it would bring.
func (c *checker) notStarted(r *Run) {
	if len(r.NotStarted) == 0 {
		return
	}
	unique(c, "notStarted", r.NotStarted)
	// The checks run before the UAs and relays start, but the host state
	// is read once the first relay has brought up the bridge.
	relays := 0
	if setOf(r.NotStarted, reasonKey)["precondition/host-state"] {
		relays = 1
	}
	for _, f := range []struct {
		name       string
		n, allowed int
	}{
		{"events.calls", r.Events.Calls, 0}, {"ngRequests", len(r.NGRequests), 0}, {"captures", len(r.Captures), 0},
		{"uas", len(r.UAs), 0}, {"relays", len(r.Relays), relays},
	} {
		if f.n > f.allowed {
			c.add(f.name, "has %d, but the run did not start (notStarted)", f.n)
		}
	}
	if r.Purpose == "smoke" && len(r.Smoke) > 0 && r.Smoke[0].OK {
		c.add("smoke[0].ok", "is true, but the run did not start (notStarted)")
	}
}

// setOf returns the keys of list as a set. A lookup in it for each element
// of another list takes linear time in all, where a scan would be quadratic.
func setOf[T any, K comparable](list []T, key func(T) K) map[K]bool {
	set := make(map[K]bool, len(list))
	for _, v := range list {
		set[key(v)] = true
	}
	return set
}

// dup reports whether k is in seen already, and adds it.
func dup[K comparable](seen map[K]bool, k K) bool {
	was := seen[k]
	seen[k] = true
	return was
}

// reasonKey returns the category and item of r, without its text.
func reasonKey(r Reason) string {
	key, _, _ := strings.Cut(string(r), ":")
	return key
}

// results checks the result block the purpose calls for.
func (c *checker) results(r *Run) {
	for _, b := range []struct {
		name     string
		set      bool
		purposes []Purpose
	}{
		{"verdict", r.Verdict != nil, []Purpose{"formal"}},
		{"outcome", r.Outcome != nil, []Purpose{"baseline", "check", "robustness"}},
		{"calibration", r.Calibration != nil, []Purpose{"calibration"}},
		{"smoke", len(r.Smoke) > 0, []Purpose{"smoke"}},
	} {
		switch want := slices.Contains(b.purposes, r.Purpose); {
		case want && !b.set:
			c.add(b.name, "is required for a %s run", r.Purpose)
		case !want && b.set:
			c.add(b.name, "is only for %v runs", b.purposes)
		}
	}
	if v := r.Verdict; v != nil {
		switch v.Value {
		case "FLAKY", "PENDING":
			c.add("verdict.value", "%s is a case-level verdict, kept in docs/acceptance.md", v.Value)
		case "PASS":
			if v.Cause != "" {
				c.add("verdict.cause", "a PASS has no cause")
			}
		case "FAIL", "INVALID":
			switch {
			case v.Cause == "":
				c.add("verdict.cause", "is required for %s", v.Value)
			case v.Value == "FAIL" && v.Cause == "environment":
				c.add("verdict.cause", "is environment, but a failure caused by the environment is recorded as INVALID")
			}
		case "BLOCKED":
			if v.Cause != "environment" {
				c.add("verdict.cause", "is %q; a BLOCKED run is blocked by its environment", v.Cause)
			}
		}
		unique(c, "verdict.reasons", v.Reasons)
		if v.Value != "PASS" && len(v.Reasons) == 0 {
			c.add("verdict.reasons", "%s needs at least one reason", v.Value)
		}
		if len(r.NotStarted) > 0 {
			if v.Value != "BLOCKED" {
				c.add("verdict.value", "is %s, but a run that did not start is BLOCKED", v.Value)
			}
			given := setOf(v.Reasons, func(n Reason) Reason { return n })
			for _, n := range r.NotStarted {
				if !given[n] {
					c.add("verdict.reasons", "lacks %q from notStarted", n)
				}
			}
		}
	}
	if o := r.Outcome; o != nil {
		unique(c, "outcome.reasons", o.Reasons)
		voidable := o.Declared == "void" || o.Declared == "injection-invalid"
		switch {
		case voidable && len(o.DeclaredReasons) == 0:
			c.add("outcome.declaredReasons", "is required for %s", o.Declared)
		case !voidable && len(o.DeclaredReasons) > 0:
			c.add("outcome.declaredReasons", "is only for void and injection-invalid")
		}
		if voidable && o.Holds {
			found := setOf(o.Reasons, reasonKey) // the text may differ
			for i, d := range o.DeclaredReasons {
				if !found[reasonKey(d)] {
					c.add(index("outcome.declaredReasons", i), "%q is not among the reasons, so the outcome does not hold", d)
				}
			}
		}
		if !o.Holds && len(o.Reasons) == 0 {
			c.add("outcome.reasons", "an outcome that does not hold needs at least one reason")
		}
		if o.Holds && len(o.NotCounted) > 0 {
			c.add("outcome.holds", "is true, but notCounted is not empty")
		}
		if len(r.NotStarted) > 0 {
			if o.Holds {
				c.add("outcome.holds", "is true for a run that did not start (notStarted)")
			}
			if !slices.Equal(o.NotCounted, r.NotStarted) {
				c.add("outcome.notCounted", "must equal notStarted")
			}
		}
	}
	if cal := r.Calibration; cal != nil {
		switch {
		case !cal.Included && cal.ExcludedReason == "":
			c.add("calibration.excludedReason", "is required when the run is not included")
		case cal.Included && cal.ExcludedReason != "":
			c.add("calibration.excludedReason", "is set, but the run is included")
		case cal.Included && len(r.NotStarted) > 0:
			c.add("calibration.included", "is true for a run that did not start (notStarted)")
		}
	}
	if r.Purpose == "smoke" && len(r.Smoke) > 0 && r.Smoke[0].Name != "run" {
		c.add("smoke[0].name", "is %q, want run", r.Smoke[0].Name)
	}
	names := map[string]bool{}
	for i, s := range r.Smoke {
		if dup(names, s.Name) {
			c.add(join(index("smoke", i), "name"), "%q is listed twice", s.Name)
		}
		switch {
		case !s.OK && s.Error == "":
			c.add(join(index("smoke", i), "error"), "is required when ok is false")
		case s.OK && s.Error != "":
			c.add(join(index("smoke", i), "error"), "is set, but ok is true")
		}
	}
}

// g0Item is what one G0 item may record: its variants, the outcomes it
// may declare, the judgment kinds that must fail when it declares fail,
// and the environments it runs in.
type g0Item struct {
	purpose  Purpose
	caseID   string
	variants []string // nil: no variant
	declared []string // nil: no outcome
	checks   []string
	envs     []string // nil: every G0 environment the purpose allows
}

func list(s ...string) []string { return s }

var (
	m20   = list("port-block", "stop-relay", "wrong-advertised-ip")
	g0a   = list("g0a-podman", "g0a-docker")
	fail  = list("fail")
	arriv = list("negative-arrival", "negative-audio")
)

// g0Items lists the G0 items. G0b runs neither T2 nor T9.
var g0Items = []g0Item{
	{"baseline", "M01", nil, list("pass"), nil, nil},
	{"baseline", "crosstalk", list("different-relay", "same-relay"), list("pass"), nil, nil},
	{"baseline", "M20", m20, list("negative"), nil, nil},
	{"baseline", "selftest", list("1"), fail, list("sdp", "packets"), nil},
	{"baseline", "selftest", list("2"), fail, list("sdp"), nil},
	{"baseline", "selftest", list("3"), fail, list("own-frequency"), nil},
	{"baseline", "selftest", list("4a"), fail, list("crosstalk"), nil},
	{"baseline", "selftest", list("4b"), fail, list("packets"), nil},
	{"baseline", "selftest", list("5"), fail, list("no-transcoding"), nil},
	{"baseline", "T1", list("0ms", "200ms", "2000ms"), list("condition"), nil, nil},
	{"baseline", "T2", nil, list("condition"), nil, g0a},
	{"baseline", "T3", list("no-stop", "late-stop"), list("injection-invalid"), nil, nil},
	{"baseline", "T4", nil, list("injection-invalid"), nil, nil},
	{"baseline", "T5", list("port-block", "stop-relay"), list("injection-invalid"), nil, nil},
	{"baseline", "T6", list("kill", "no-auto-rec", "wrong-ip-no-auto-rec"), list("void"), nil, nil},
	{"baseline", "T7", nil, fail, arriv, nil},
	{"baseline", "T8", list("1.5s", "400ms"), list("void"), nil, nil},
	{"baseline", "T9", nil, fail, arriv, g0a},
	// G4's NAT cases run as G0a items, out of the G0 baseline suite.
	{"baseline", "N01", list("preserve"), list("pass"), nil, list("g0a-podman")},
	{"baseline", "N02", list("rewrite"), list("pass"), nil, list("g0a-podman")},
	// G4's fork case runs in the lab only, also out of the suite.
	{"baseline", "X01", list("first", "second"), list("pass"), nil, list("g0b")},
	// So does G4's session timer case.
	{"baseline", "M15-P2", list("update"), list("pass"), nil, list("g0b")},
	{"calibration", "M01", nil, nil, nil, nil},
	{"calibration", "M20", m20, nil, nil, nil},
	{"calibration", "T2", nil, nil, nil, g0a},
	{"robustness", "M20", list("port-block", "stop-relay"), list("negative", "injection-invalid", "void"), nil, nil},
	{"smoke", "M01", nil, nil, nil, nil},
	{"smoke", "M20", list("port-block"), nil, nil, nil},
}

// G0Item is one G0 item: a case of a purpose, its variants, the outcomes
// it may declare, the judgment kinds that must fail when it declares
// fail, and the environments it runs in. A nil list means no variant, no
// outcome, or every G0 environment the purpose allows.
type G0Item struct {
	Purpose  Purpose
	CaseID   string
	Variants []string
	Declared []Declared
	Checks   []string
	Envs     []Environment
}

// G0Items returns a copy of the G0 items that Validate holds G0 runs to.
func G0Items() []G0Item {
	items := make([]G0Item, len(g0Items))
	for i, it := range g0Items {
		items[i] = G0Item{
			Purpose:  it.purpose,
			CaseID:   it.caseID,
			Variants: slices.Clone(it.variants),
			Declared: convert[Declared](it.declared),
			Checks:   slices.Clone(it.checks),
			Envs:     convert[Environment](it.envs),
		}
	}
	return items
}

// convert returns s as a list of T, nil if s is nil.
func convert[T ~string](s []string) []T {
	if s == nil {
		return nil
	}
	out := make([]T, len(s))
	for i, v := range s {
		out[i] = T(v)
	}
	return out
}

// formalCaseID matches every case ID in docs/acceptance.md.
var formalCaseID = regexp.MustCompile(`^[A-Z]+[0-9]{2}(-[A-Z0-9]+)?$`)

// item checks the case, variant and declared outcome against g0Items.
func (c *checker) item(r *Run) {
	if !r.g0() {
		if !formalCaseID.MatchString(r.CaseID) {
			c.add("caseID", "%q does not match %s", r.CaseID, formalCaseID)
		}
		return
	}
	var rows []g0Item
	for _, it := range g0Items {
		if it.purpose == r.itemPurpose() && it.caseID == r.CaseID {
			rows = append(rows, it)
		}
	}
	if rows == nil {
		c.add("caseID", "%q is not a G0 %s item", r.CaseID, r.Purpose)
		return
	}
	i := slices.IndexFunc(rows, func(it g0Item) bool {
		return slices.Contains(it.variants, string(r.Variant)) || it.variants == nil && r.Variant == ""
	})
	if i < 0 {
		var all []string
		for _, it := range rows {
			all = append(all, it.variants...)
		}
		if all == nil {
			c.add("variant", "is %q, but %s has no variant", r.Variant, r.CaseID)
		} else {
			c.add("variant", "is %q, want one of %s", r.Variant, strings.Join(all, ", "))
		}
		return
	}
	it := rows[i]
	if it.envs != nil && !slices.Contains(it.envs, string(r.Environment)) {
		c.add("environment", "%s does not run in %s", r.CaseID, r.Environment)
	}
	if r.Outcome != nil && !slices.Contains(it.declared, string(r.Outcome.Declared)) {
		c.add("outcome.declared", "is %s, but %s %s declares %s", r.Outcome.Declared, r.CaseID, r.Variant, strings.Join(it.declared, " or "))
	}
}

// reruns checks the reruns of a baseline or formal run. A run voided or
// with an ineffective injection is run again at most once, and T8 400ms
// up to three times for a pause that missed the anchor check. A run blocked
// by maintenance is run again once, outside those limits.
func (c *checker) reruns(r *Run) {
	if len(r.Reruns) > 0 && r.Purpose != "baseline" && r.Purpose != "formal" {
		c.add("reruns", "are only for baseline and formal runs")
	}
	n := map[RerunCategory]int{}
	ids := map[RunID]bool{}
	for i, rr := range r.Reruns {
		n[rr.Category]++
		if len(rr.Reasons) == 0 {
			c.add(join(index("reruns", i), "reasons"), "needs at least one reason")
		}
		// Run IDs start with the time, so they sort by it.
		switch {
		case rr.RunID >= r.RunID:
			c.add(join(index("reruns", i), "runID"), "%s is not earlier than this run, %s", rr.RunID, r.RunID)
		case dup(ids, rr.RunID):
			c.add(join(index("reruns", i), "runID"), "%s is listed twice", rr.RunID)
		}
		if rr.Category == "t8-pause" && (r.CaseID != "T8" || r.Variant != "400ms") {
			c.add(join(index("reruns", i), "category"), "t8-pause is only for T8 400ms")
		}
	}
	if n["void-or-invalid"]+n["environment"] > 1 {
		c.add("reruns", "has %d void-or-invalid and environment reruns, at most 1", n["void-or-invalid"]+n["environment"])
	}
	if n["maintenance"] > 1 {
		c.add("reruns", "has %d maintenance reruns, at most 1", n["maintenance"])
	}
	if n["t8-pause"] > 3 {
		c.add("reruns", "has %d t8-pause reruns, at most 3", n["t8-pause"])
	}
}

// media reports whether r is a media run, one with UAs.
func (r *Run) media() bool { return len(r.UAs) > 0 }

// Uncalled reports whether r is INVALID and has no UAs, so that there is no
// call to judge.
func (r *Run) Uncalled() bool {
	return !r.media() && r.Verdict != nil && r.Verdict.Value == "INVALID"
}

// passes reports whether r is a smoke run whose run check is ok, a PASS
// or an outcome that holds.
func (r *Run) passes() bool {
	return r.Purpose == "smoke" && !r.failed("run") || r.Verdict != nil && r.Verdict.Value == "PASS" || r.Outcome != nil && r.Outcome.Holds
}

// failed reports whether the smoke check called name failed. Such a run
// may lack what that check would have produced.
func (r *Run) failed(name string) bool {
	return slices.ContainsFunc(r.Smoke, func(s SmokeCheck) bool { return s.Name == name && !s.OK })
}

// unique reports the second of two equal elements.
func unique[T comparable](c *checker, path string, list []T) {
	seen := map[T]bool{}
	for i, v := range list {
		if dup(seen, v) {
			c.add(index(path, i), "%v is listed twice", v)
		}
	}
}

// inputs checks the commits, oracle hash, seed and events.
func (c *checker) inputs(r *Run) {
	if r.Commits.Lab == "" && (r.Environment == "g0b" || r.Environment == "lab") {
		c.add("commits.lab", "is required in %s", r.Environment)
	}
	switch {
	case r.Purpose == "smoke" || r.Purpose == "calibration":
		if r.OracleSHA256 != "" {
			c.add("oracleSHA256", "is set, but a %s run uses no oracle-v1.json", r.Purpose)
		}
	case r.media() && r.OracleSHA256 == "":
		c.add("oracleSHA256", "is required for a %s media run", r.Purpose)
	// The hash is fixed before the run, so one that did not start, and has
	// no UAs, may keep it.
	case !r.media() && r.OracleSHA256 != "" && len(r.NotStarted) == 0:
		c.add("oracleSHA256", "is set, but this is not a media run")
	}
	if r.Seed == nil && r.Purpose != "smoke" {
		c.add("seed", "is required for a %s run", r.Purpose)
	}
	if r.Seed != nil {
		unique(c, "seed.controls", r.Seed.Controls)
	}
	unique(c, "resolved.callIDs", r.Resolved.CallIDs)
	calls := setOf(r.Resolved.CallIDs, func(id string) string { return id })
	ports := map[[4]string]bool{}
	for i, p := range r.Resolved.RelayPorts {
		if p.Port < 1 || p.Port > 65535 {
			c.add(join(index("resolved.relayPorts", i), "port"), "is %d, want 1 to 65535", p.Port)
		}
		if !calls[p.CallID] {
			c.add(join(index("resolved.relayPorts", i), "callID"), "%q is not in resolved.callIDs", p.CallID)
		}
		// Not by port: a relay may give a later call a port it released.
		if dup(ports, [4]string{p.Relay, p.CallID, p.UA, string(p.Component)}) {
			c.add(index("resolved.relayPorts", i), "the %s port of %q towards %q for %q is listed twice", p.Component, p.Relay, p.UA, p.CallID)
		}
	}
	if r.Events.Calls != len(r.Resolved.CallIDs) {
		c.add("events.calls", "is %d, but resolved.callIDs has %d", r.Events.Calls, len(r.Resolved.CallIDs))
	}
	for _, f := range []struct {
		name string
		n    int
	}{{"ngCommands", r.Events.NGCommands}, {"faultInjections", r.Events.FaultInjections}} {
		if f.n < 0 {
			c.add(join("events", f.name), "is negative")
		}
	}
	// A retransmission is a request of its own but reuses the cookie.
	switch n, q := r.Events.NGCommands, len(r.NGRequests); {
	case n == 0 && q > 0, n > 0 && q == 0:
		c.add("events.ngCommands", "is %d, but ngRequests has %d", n, q)
	case n > q:
		c.add("events.ngCommands", "is %d, over the %d NG requests", n, q)
	}
	for i, q := range r.NGRequests {
		if q.Bytes <= 0 {
			c.add(join(index("ngRequests", i), "bytes"), "is %d, want a positive size", q.Bytes)
		}
		if q.At.Before(r.Start) || q.At.After(r.End) {
			c.add(join(index("ngRequests", i), "at"), "is not between start and end")
		}
	}
}

// files checks the evidence files and that no two files, captures or
// injections share an ID.
func (c *checker) files(r *Run) {
	seen, paths := map[ID]bool{}, map[RelPath]bool{}
	id := func(path string, id ID) {
		if dup(seen, id) {
			c.add(path, "%s is used twice", id)
		}
	}
	byPath, byHash := map[RelPath]int{}, map[SHA256]int{}
	for i, f := range r.Files {
		p := index("files", i)
		id(join(p, "id"), f.ID)
		if dup(paths, f.Path) {
			c.add(join(p, "path"), "%s is listed twice", f.Path)
		}
		byPath[f.Path] = i
		switch j, ok := byHash[f.SHA256]; {
		case !ok:
			byHash[f.SHA256] = i
		case r.Files[j].Bytes != f.Bytes:
			c.add(join(p, "bytes"), "is %d, but files[%d] has the same sha256 and %d", f.Bytes, j, r.Files[j].Bytes)
		}
		switch {
		case f.Bytes < 0:
			c.add(join(p, "bytes"), "is negative")
		case f.Bytes == 0 && f.SHA256 != emptySHA256:
			c.add(join(p, "sha256"), "is not the SHA-256 of no bytes, but bytes is 0")
		case f.Bytes > 0 && f.SHA256 == emptySHA256:
			c.add(join(p, "bytes"), "is %d, but sha256 is the SHA-256 of no bytes", f.Bytes)
		}
		// NAME_MAX on Linux.
		if slices.ContainsFunc(strings.Split(string(f.Path), "/"), func(e string) bool { return len(e) > 255 }) {
			c.add(join(p, "path"), "has a name over 255 bytes")
		}
	}
	// A path is not also a directory of another.
	for i, f := range r.Files {
		for dir, _, ok := cutLast(string(f.Path)); ok; dir, _, ok = cutLast(dir) {
			if j, ok := byPath[RelPath(dir)]; ok {
				c.add(join(index("files", i), "path"), "is under %s, but files[%d] is a file", dir, j)
			}
		}
	}
	for i, cp := range r.Captures {
		id(join(index("captures", i), "id"), cp.ID)
	}
	for i, in := range r.Injections {
		id(join(index("injections", i), "id"), in.ID)
	}
}

// emptySHA256 is the SHA-256 of no bytes.
const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// cutLast cuts s around its last slash.
func cutLast(s string) (before, after string, found bool) {
	if i := strings.LastIndexByte(s, '/'); i >= 0 {
		return s[:i], s[i+1:], true
	}
	return s, "", false
}

// fileRef checks that id, if set, names a file of one of the kinds.
func (c *checker) fileRef(r *Run, path string, id ID, kinds ...FileKind) {
	if c.kinds == nil {
		c.kinds = map[ID]FileKind{}
		for _, f := range slices.Backward(r.Files) {
			c.kinds[f.ID] = f.Kind // of two files with one ID, the first
		}
	}
	switch got, ok := c.kinds[id]; {
	case id == "":
	case !ok:
		c.add(path, "%s is not in files", id)
	case !slices.Contains(kinds, got):
		var want []string
		for _, k := range kinds {
			want = append(want, string(k))
		}
		c.add(path, "%s is a %s file, want %s", id, got, strings.Join(want, " or "))
	}
}

// tcpdumpCount matches a count tcpdump prints on stderr when it stops.
var tcpdumpCount = regexp.MustCompile(`(?m)^([0-9]+) packets? (captured|received by filter|dropped by kernel)$`)

// mayHaveLost reports whether cp leaves open that it lost a packet:
// tcpdump did not exit 0, printed no statistics, reported a kernel or
// interface drop, or its filter received a packet it neither captured nor
// dropped; or the pcap ends inside a record or may lack a datagram.
func (cp Capture) mayHaveLost() bool {
	n := map[string]int{}
	for _, m := range tcpdumpCount.FindAllStringSubmatch(string(cp.Stderr), -1) {
		n[m[2]], _ = strconv.Atoi(m[1])
	}
	return cp.Stop.ExitCode != 0 || !cp.TailComplete || cp.Lost != "" || !cp.StatsPrinted || cp.KernelDrops == nil || *cp.KernelDrops > 0 || cp.DroppedByInterface != nil && *cp.DroppedByInterface > 0 ||
		n["received by filter"] != n["captured"]+n["dropped by kernel"]
}

// processes checks the UAs and relays.
func (c *checker) processes(r *Run) {
	if len(r.UAs) == 0 && r.g0() && len(r.NotStarted) == 0 && !r.failed("run") {
		c.add("uas", "is required in %s", r.Environment)
	}
	names := map[Name]bool{}
	for i, ua := range r.UAs {
		p := index("uas", i)
		if dup(names, ua.Name) {
			c.add(join(p, "name"), "%s is used twice", ua.Name)
		}
		if len(ua.Argv) == 0 || ua.Argv[0] != "pjsua" {
			c.add(join(p, "argv"), "must start with pjsua")
		}
		c.fileRef(r, join(p, "wav"), ua.WAV, "wav")
		c.fileRef(r, join(p, "log"), ua.Log, "pjsua-log")
		c.fileRef(r, join(p, "stdout"), ua.Stdout, "pjsua-stdout")
		c.fileRef(r, join(p, "wavPoll"), ua.WAVPoll, "wav-poll")
		if (ua.WAV == "" || ua.Stdout == "" || ua.WAVPoll == "") && r.passes() {
			c.add(p, "lacks its recording, stdout or polls, so the run cannot pass")
		}
	}
	// UAs and relays run on a machine in build.kernels; in the lab, on a VM.
	hosts, vms := r.hosts(), map[Name]bool{}
	for _, k := range r.Build.Kernels {
		vms[k.Host] = k.Role == "vm"
	}
	host := func(path string, h Name) {
		switch {
		case r.Libvirt() && !vms[h]:
			c.add(path, "%s is not a VM in build.kernels", h)
		case !hosts[h]:
			c.add(path, "%s is not a host in build.kernels", h)
		}
	}
	for i, ua := range r.UAs {
		host(join(index("uas", i), "host"), ua.Host)
	}
	for i, p := range r.Relays {
		host(join(index("relays", i), "host"), p.Host)
	}
	// Every G0 call goes through a relay that Kamailio drives over NG. The
	// NG requests are taken only from the bridge capture, when it lost no
	// packet.
	if r.g0() && r.Events.Calls > 0 && !r.failed("run") {
		if len(r.Relays) == 0 {
			c.add("relays", "is required for a G0 run with calls")
		}
		lost := slices.ContainsFunc(r.Captures, func(cp Capture) bool { return cp.ID == "bridge" && cp.mayHaveLost() })
		if len(r.NGRequests) == 0 && !lost {
			c.add("ngRequests", "is required for a G0 run with calls")
		}
	}
	relays := map[Name]bool{}
	for i, p := range r.Relays {
		if dup(relays, p.Name) {
			c.add(join(index("relays", i), "name"), "%s is used twice", p.Name)
		}
		if len(p.Argv) == 0 {
			c.add(join(index("relays", i), "argv"), "is required")
		}
	}
	for i, p := range r.Resolved.RelayPorts {
		if !relays[Name(p.Relay)] {
			c.add(join(index("resolved.relayPorts", i), "relay"), "%q is not in relays", p.Relay)
		}
		if !names[Name(p.UA)] {
			c.add(join(index("resolved.relayPorts", i), "ua"), "%q is not in uas", p.UA)
		}
	}
	for i, q := range r.NGRequests {
		if !relays[Name(q.Relay)] {
			c.add(join(index("ngRequests", i), "relay"), "%q is not in relays", q.Relay)
		}
	}
}

// imageList checks that each image has a name and is listed once, and
// its patch and SBOM when set. It returns the image IDs.
func (c *checker) imageList(r *Run) map[ImageID]bool {
	if len(r.Build.Images) == 0 {
		c.add("build.images", "needs at least one image")
	}
	ids, names := map[ImageID]bool{}, map[string]bool{}
	for i, im := range r.Build.Images {
		p := index("build.images", i)
		if im.Name == "" {
			c.add(join(p, "name"), "is required")
		}
		if byID, byName := dup(ids, im.ID), dup(names, im.Name); byID || byName {
			c.add(p, "%q %s is listed twice", im.Name, im.ID)
		}
		if pt := im.Upstream.Patch; pt != nil && fmt.Sprintf("%x", sha256.Sum256([]byte(pt.Content))) != string(pt.SHA256) {
			c.add(join(p, "upstream.patch.sha256"), "is not the SHA-256 of content")
		}
		c.fileRef(r, join(p, "sbom"), im.SBOM, "sbom")
	}
	return ids
}

// images checks the image build inputs and that every UA and relay image
// is listed.
func (c *checker) images(r *Run) {
	ids := c.imageList(r)
	for i, im := range r.Build.Images {
		p := index("build.images", i)
		if strings.HasPrefix(im.Ref, OurImages) {
			for _, f := range []struct {
				name    string
				missing bool
			}{
				{"base", im.Base == ""}, {"aptSnapshot", im.AptSnapshot == nil},
				{"upstream.commit", im.Upstream.Commit == "" && !im.Upstream.FromPackages}, {"sbom", im.SBOM == ""},
			} {
				if f.missing {
					c.add(join(p, f.name), "is required for an image we build")
				}
			}
			if im.RepoDigest != "" {
				c.add(join(p, "repoDigest"), "is set, but a local build has no digest others can pull")
			}
		} else if !PinnedRef(im.Ref).Valid() {
			c.add(join(p, "ref"), "%s neither starts with %s nor is a reference in lower case pinned by digest", im.Ref, OurImages)
		} else if im.RepoDigest == "" {
			c.add(join(p, "repoDigest"), "is required for a pulled image")
		} else if _, d, _ := strings.Cut(string(im.RepoDigest), "@"); !strings.HasSuffix(im.Ref, "@"+d) {
			c.add(join(p, "repoDigest"), "%s is not the digest of ref", d)
		}
		if im.Upstream.Version == "" {
			c.add(join(p, "upstream.version"), "is required")
		}
		switch u := im.Upstream; {
		case !u.FromPackages:
		case !strings.HasPrefix(im.Ref, OurImages):
			c.add(join(p, "upstream.fromPackages"), "is only for an image we build")
		case u.Commit != "":
			c.add(join(p, "upstream.fromPackages"), "is set, but the image has an upstream commit")
		case u.Patch != nil:
			c.add(join(p, "upstream.fromPackages"), "is set, but the image has an upstream patch")
		}
	}
	listed := func(path string, id ImageID) {
		if !ids[id] {
			c.add(path, "%s is not in build.images", id)
		}
	}
	for i, ua := range r.UAs {
		listed(join(index("uas", i), "image"), ua.Image)
	}
	for i, p := range r.Relays {
		listed(join(index("relays", i), "image"), p.Image)
	}
	if len(r.UAs) > 0 && r.Build.Pjsua == nil {
		c.add("build.pjsua", "is required with UAs")
	}
}

// toolsAndKernels checks the tool versions and kernels.
func (c *checker) toolsAndKernels(r *Run) {
	t := r.Build.Tools
	for _, f := range []struct{ name, v string }{
		{"tcpdump", t.Tcpdump}, {"libpcap", t.Libpcap}, {"go", t.Go}, {"containerRuntime", t.ContainerRuntime},
	} {
		if f.v == "" {
			c.add(join("build.tools", f.name), "is required")
		}
	}
	if t.Pjsua == "" && r.media() {
		c.add("build.tools.pjsua", "is required for a media run")
	}
	if len(r.Build.Kernels) == 0 {
		c.add("build.kernels", "needs at least one kernel")
	}
	hosts := map[Name]bool{}
	for i, k := range r.Build.Kernels {
		if dup(hosts, k.Host) {
			c.add(join(index("build.kernels", i), "host"), "%s is listed twice", k.Host)
		}
		if k.Release == "" {
			c.add(join(index("build.kernels", i), "release"), "is required")
		}
		// Hosts are named by role: published evidence must not carry hostnames.
		if k.Role != "vm" && string(k.Host) != string(k.Role) {
			c.add(join(index("build.kernels", i), "host"), "is %s, want the role %s", k.Host, k.Role)
		}
	}
	if r.Libvirt() && !slices.ContainsFunc(r.Build.Kernels, func(k Kernel) bool { return k.Role == "lab-host" }) {
		c.add("build.kernels", "needs the lab-host in %s", r.Environment)
	}
	if r.g0a() && !hosts["g0a-host"] {
		c.add("build.kernels", "needs the g0a-host in %s", r.Environment)
	}
}

// Libvirt reports whether r ran on the lab's VMs.
func (r *Run) Libvirt() bool { return r.Environment == "g0b" || r.Environment == "lab" }

// heldKeys are the reasons of the gates a G0b run takes before it reads
// the lab: those of its pre-check, and its monitors.
var heldKeys = []string{
	"precondition/lab-build", "precondition/needs-revert", "precondition/lab-snapshot-state",
	"precondition/clean-start", "observation-requirement/monitor-ready",
}

// heldBeforeLab reports whether r is a G0b run that only such gates held
// back and that has no lab record.
func (r *Run) heldBeforeLab() bool {
	return r.Environment == "g0b" && len(r.NotStarted) > 0 && r.Lab == nil &&
		!slices.ContainsFunc(r.NotStarted, func(n Reason) bool { return !slices.Contains(heldKeys, reasonKey(n)) })
}

// heldBeforeLab checks r's images, which the lab build records, and that
// r has nothing it would read from the lab.
func (c *checker) heldBeforeLab(r *Run) {
	b := r.Build
	c.imageList(r)
	for _, f := range []struct {
		name string
		set  bool
	}{
		{"clocks", r.Clocks != nil}, {"kamailio", r.Kamailio != nil}, {"build.kernels", len(b.Kernels) > 0},
		{"build.platform", b.Platform != nil}, {"build.kubernetes", b.Kubernetes != nil},
	} {
		if f.set {
			c.add(f.name, "is set, but the run was held back before it read the lab (no lab)")
		}
	}
}

// platform checks the virtualization platform, the cluster and how each
// VM booted.
func (c *checker) platform(r *Run) {
	if r.Libvirt() && r.Build.Platform == nil {
		c.add("build.platform", "is required in %s", r.Environment)
	}
	if p := r.Build.Platform; p != nil {
		for _, f := range []struct{ name, v string }{{"libvirt", p.Libvirt}, {"qemu", p.QEMU}, {"cpuModel", p.CPUModel}} {
			if f.v == "" {
				c.add(join("build.platform", f.name), "is required")
			}
		}
	}
	if k := r.Build.Kubernetes; k == nil {
		if r.Libvirt() || r.Environment == "kind" {
			c.add("build.kubernetes", "is required in %s", r.Environment)
		}
	} else {
		for _, f := range []struct {
			name, v string
			need    bool
		}{
			{"version", k.Version, true}, {"containerd", k.Containerd, true}, {"runc", k.Runc, true},
			{"cniPlugins", k.CNIPlugins, r.Libvirt()}, {"flannel", k.Flannel, r.Libvirt()},
		} {
			if f.need && f.v == "" {
				c.add(join("build.kubernetes", f.name), "is required")
			}
		}
	}
	for i, k := range r.Build.Kernels {
		p := index("build.kernels", i)
		switch {
		case k.Role == "vm" && !r.Libvirt():
			c.add(join(p, "role"), "is vm, but only g0b and lab runs have VMs, not %s", r.Environment)
		case k.Role == "vm" && k.Boot == nil:
			c.add(join(p, "boot"), "is required for a lab VM")
		case k.Role != "vm" && k.Boot != nil:
			c.add(join(p, "boot"), "is only for a VM")
		}
		if b := k.Boot; b != nil {
			p = join(p, "boot")
			for _, f := range []struct{ name, v string }{{"kernelPath", b.KernelPath}, {"initrdPath", b.InitrdPath}} {
				if !path.IsAbs(f.v) {
					c.add(join(p, f.name), "%q is not an absolute path", f.v)
				}
			}
			for _, f := range []struct{ name, v string }{{"cmdline", b.Cmdline}, {"procCmdline", b.ProcCmdline}} {
				if f.v == "" {
					c.add(join(p, f.name), "is required")
				}
			}
			c.fileRef(r, join(p, "record"), b.Record, "boot-check")
		}
	}
}

// numeric matches the effective value of a modparam.
var numeric = regexp.MustCompile(`^-?[0-9]+$`)

// kamailio checks the Kamailio record that G0 runs need.
func (c *checker) kamailio(r *Run) {
	k := r.Kamailio
	if k == nil {
		if r.g0() && len(r.NotStarted) == 0 && !r.failed("run") {
			c.add("kamailio", "is required in %s", r.Environment)
		}
		return
	}
	if !slices.ContainsFunc(r.Build.Images, func(im Image) bool { return im.ID == k.Image }) {
		c.add("kamailio.image", "%s is not in build.images", k.Image)
	}
	for _, m := range []string{"rtpengine.ping_interval", "rtpengine.ping_mode"} {
		if !numeric.MatchString(k.Modparams[m]) {
			c.add("kamailio.modparams", "%s is %q, want its effective number", m, k.Modparams[m])
		}
	}
	// Both settings are read at the start and at the end.
	want := []CfgRead{{At: "start", Group: "core", Name: "use_dns_failover"}, {At: "start", Group: "tm", Name: "cancel_b_method"},
		{At: "end", Group: "core", Name: "use_dns_failover"}, {At: "end", Group: "tm", Name: "cancel_b_method"}}
	for _, w := range want {
		n := 0
		for _, got := range k.CfgReads {
			if got.At == w.At && got.Group == w.Group && got.Name == w.Name {
				n++
			}
		}
		if n != 1 {
			c.add("kamailio.cfgReads", "has %d reads of %s %s.%s, want 1", n, w.At, w.Group, w.Name)
		}
	}
	if len(k.CfgReads) != len(want) {
		c.add("kamailio.cfgReads", "has %d reads, want %d", len(k.CfgReads), len(want))
	}
	for i, r := range k.CfgReads {
		switch {
		case r.Source == "config" && r.Reason == "":
			c.add(join(index("kamailio.cfgReads", i), "reason"), "is required for a value from the config")
		case r.Source != "config" && r.Reason != "":
			c.add(join(index("kamailio.cfgReads", i), "reason"), "is only for a value from the config")
		}
	}
}

// executorRef matches a reference to the executor image, which the lab
// does not build with its own images, so it is not in build.images: the
// lab's, also through kind's registry on localhost:PORT, or the released
// one, with an optional tag in OCI's grammar and an optional digest.
var executorRef = regexp.MustCompile(`^(localhost(:[0-9]+)?|ghcr\.io/thc1006)/dra-voip/voip-kamailio-executor(:[A-Za-z0-9_][A-Za-z0-9._-]{0,127})?(@sha256:[0-9a-f]{64})?$`)

// G2Guards are g2.cfg's guards, which log a line each time they refuse.
var G2Guards = []string{"G2-EVIDENCE-SOURCE", "G2-SHARED-ADDRESS", "G2-UNLISTED-DESTINATION"}

// GuardLines counts, in log, a Kamailio log of g2.cfg, the lines of
// each of g2.cfg's guards and its G2-FORBIDDEN lines, one per 403 reply.
// A log without G2-READY, as g2path.sh and g2_record keep when kubectl
// logs fails, may lack some: an error then comes with the counts.
func GuardLines(log string) (map[string]int64, int64, error) {
	lines := map[string]int64{}
	for _, k := range G2Guards {
		lines[k] = int64(strings.Count(log, "<script>: "+k))
	}
	var err error
	if !strings.Contains(log, "<script>: G2-READY") {
		err = errors.New("the log has no G2-READY line, so it may lack guard lines")
	}
	return lines, int64(strings.Count(log, "<script>: G2-FORBIDDEN")), err
}

// g2 checks the G2 record, which a run of g2.cfg that path judge -formal
// judged must have.
func (c *checker) g2(r *Run) {
	g := r.G2
	if g == nil {
		// The run's own run.json comes before the judge fills g2.
		if slices.ContainsFunc(r.Files, func(f File) bool { return f.ID == "kamailio-cfg" && f.Path == "kamailio/g2.cfg" }) &&
			slices.ContainsFunc(r.Judgments, func(j Judgment) bool { return j.Kind == "path" }) {
			c.add("g2", "is required for a judged run of g2.cfg")
		}
		return
	}
	switch m := executorRef.FindStringSubmatch(g.ExecutorImage.Ref); {
	case m == nil:
		c.add("g2.executorImage.ref", "%s is not a reference to the executor image", g.ExecutorImage.Ref)
	case m[4] != "" && m[4][1:] != string(g.ExecutorImage.Digest):
		c.add("g2.executorImage.ref", "names digest %s, but digest is %s", m[4][1:], g.ExecutorImage.Digest)
	}
	c.fileRef(r, "g2.setAuthority", g.SetAuthority, "api-snapshot")
	c.fileRef(r, "g2.controlTerm", g.ControlTerm, "api-snapshot")
	// The counts are absent only when Kamailio's log could not be counted,
	// which voids path-kamailio-guards.
	if g.GuardLines == nil && g.Replies403 == nil {
		if !slices.ContainsFunc(r.Judgments, func(j Judgment) bool { return j.ID == "path-kamailio-guards" && j.Result == "void" }) {
			c.add("g2.guardLines", "is required unless path-kamailio-guards is void")
		}
		return
	}
	for _, k := range G2Guards {
		if n, ok := g.GuardLines[k]; !ok || n < 0 {
			c.add("g2.guardLines", "%s is %d, %v; want a count", k, n, ok)
		}
	}
	if len(g.GuardLines) != len(G2Guards) {
		c.add("g2.guardLines", "has %d guards, want %v", len(g.GuardLines), G2Guards)
	}
	switch {
	case g.Replies403 == nil:
		c.add("g2.replies403", "is required with guardLines")
	case *g.Replies403 < 0:
		c.add("g2.replies403", "is %d, negative", *g.Replies403)
	}
}

// g0a reports whether r ran in G0a, whose single capture point is the
// bridge.
func (r *Run) g0a() bool { return r.Environment == "g0a-podman" || r.Environment == "g0a-docker" }

// hosts returns the hosts in build.kernels.
func (r *Run) hosts() map[Name]bool {
	return setOf(r.Build.Kernels, func(k Kernel) Name { return k.Host })
}

// slack is how far outside the run a time may lie: room for the clock of
// a VM and for a sample taken just before or after the run. A time of
// another day, year or time zone lies outside it.
const slack = time.Minute

// during reports t unless it lies within slack plus extra of the run.
func (c *checker) during(r *Run, path string, t time.Time, extra time.Duration) {
	if !t.IsZero() && (t.Before(r.Start.Add(-slack-extra)) || t.After(r.End.Add(slack+extra))) {
		c.add(path, "is %s, not within %v of the run", t.Format(time.RFC3339Nano), slack+extra)
	}
}

// captures checks the capture points.
func (c *checker) captures(r *Run) {
	if len(r.Captures) == 0 && r.g0() && len(r.NotStarted) == 0 && !r.failed("run") {
		c.add("captures", "is required in %s", r.Environment)
	}
	hosts := r.hosts()
	needTx := r.g0a() && !r.failed("run") && !r.failed("link-stats")
	expect := map[ID]CaptureExpect{}
	for _, h := range r.CaptureHealth {
		expect[h.Capture] = h.Expect
	}
	vms := map[Name]bool{}
	for _, k := range r.Build.Kernels {
		vms[k.Host] = k.Role == "vm"
	}
	for i, cp := range r.Captures {
		p := index("captures", i)
		if !hosts[cp.Host] {
			c.add(join(p, "host"), "%s is not a host in build.kernels", cp.Host)
		}
		switch sum := fmt.Sprintf("%x", sha256.Sum256([]byte(cp.Filter))); {
		case cp.Filter == "" && cp.FilterSHA256 != "":
			c.add(join(p, "filterSHA256"), "is set, but there is no filter")
		case cp.Filter != "" && string(cp.FilterSHA256) != sum:
			c.add(join(p, "filterSHA256"), "is not the SHA-256 of filter")
		}
		for _, f := range []struct{ name, v string }{
			{"netns", cp.Netns}, {"interface", cp.Interface}, {"tcpdump", cp.Tcpdump}, {"libpcap", cp.Libpcap},
		} {
			if f.v == "" {
				c.add(join(p, f.name), "is required")
			}
		}
		// The checks that pass when a capture holds no packet against their
		// rule (g0a's notSeen) read the taps and the bridge whole: in G0b
		// only a relay VM's capture may take a filter, of lo, the gate's NG
		// connection, whose health, if any, expects ng-backend, or of any
		// interface, which expects relay-vm. A run that failed before the
		// call has no health to read.
		want := map[string]CaptureExpect{"lo": "ng-backend", "any": "relay-vm"}[cp.Interface]
		if e, ok := expect[cp.ID]; r.g0() && cp.Filter != "" && (r.g0a() || !vms[cp.Host] || want == "" || ok && e != want) {
			c.add(join(p, "filter"), "is set, but only a G0b capture of the NG backend on a relay VM's lo, or of all its interfaces, takes one")
		}
		if cp.Snaplen <= 0 {
			c.add(join(p, "snaplen"), "is %d, want a positive length", cp.Snaplen)
		}
		if cp.End.Before(cp.Start) {
			c.add(join(p, "end"), "is before start")
		}
		c.during(r, join(p, "start"), cp.Start, 0)
		c.during(r, join(p, "end"), cp.End, 0)
		for j, s := range cp.Promisc {
			c.during(r, join(index(join(p, "promisc"), j), "at"), s.At, 0)
		}
		for _, f := range []struct {
			name string
			n    *int
		}{{"kernelDrops", cp.KernelDrops}, {"droppedByInterface", cp.DroppedByInterface}} {
			switch {
			case f.n != nil && *f.n < 0:
				c.add(join(p, f.name), "is negative")
			case f.n != nil && !cp.StatsPrinted:
				c.add(join(p, f.name), "is set, but statsPrinted is false")
			}
		}
		// tcpdump prints the kernel drops whenever it prints statistics.
		if cp.StatsPrinted && cp.KernelDrops == nil {
			c.add(join(p, "kernelDrops"), "is required when statsPrinted is true")
		}
		// Unicast between bridge ports is seen only in promiscuous mode.
		if r.g0a() && len(cp.Promisc) == 0 {
			c.add(join(p, "promisc"), "is required on the G0a bridge")
		}
		c.fileRef(r, join(p, "pcap"), cp.PCAP, "pcap")
		c.fileRef(r, join(p, "stderrFile"), cp.StderrFile, "tcpdump-stderr")
		c.captureStop(r, p, cp, needTx)
	}
}

// captureStop checks how a capture ended. needTx says whether a capture
// must record tx_dropped.
func (c *checker) captureStop(r *Run, p string, cp Capture, needTx bool) {
	if cp.Filter != "" && cp.FilterValidation == "" {
		c.add(join(p, "filterValidation"), "is required with a filter")
	}
	c.fileRef(r, join(p, "filterValidation"), cp.FilterValidation, "filter-validation")
	if !cp.ImmediateMode {
		// Without it, up to a second of packets may never reach the file.
		c.add(join(p, "immediateMode"), "is false, but tcpdump must run with --immediate-mode")
	}
	switch {
	case cp.Stop.Signal == "none" && cp.Stop.At != nil:
		c.add(join(p, "stop.at"), "is set, but the signal is none")
	case cp.Stop.Signal != "none" && cp.Stop.At == nil:
		c.add(join(p, "stop.at"), "is required when a signal was sent")
	case cp.Stop.At != nil && cp.Stop.At.Before(cp.Start):
		c.add(join(p, "stop.at"), "is before start")
	case cp.Stop.At != nil && cp.Stop.At.After(cp.End):
		c.add(join(p, "stop.at"), "is after end")
	}
	switch {
	case cp.LastPacketAt == nil:
	case cp.LastPacketAt.Before(cp.Start):
		c.add(join(p, "lastPacketAt"), "is before start")
	case cp.LastPacketAt.After(cp.End):
		c.add(join(p, "lastPacketAt"), "is after end")
	}
	switch tx := cp.TxDropped; {
	case tx == nil:
		if needTx {
			c.add(join(p, "txDropped"), "is required on the G0a bridge")
		}
	case !r.g0a():
		c.add(join(p, "txDropped"), "is only for the G0a bridge")
	default:
		if tx.After < tx.Before {
			c.add(join(p, "txDropped.after"), "is %d, before was %d", tx.After, tx.Before)
		}
		c.fileRef(r, join(p, "txDropped.stats"), tx.Stats, "link-stats")
	}
}

// directions checks the RTP loss of each direction.
func (c *checker) directions(r *Run) {
	switch {
	case len(r.NotStarted) > 0 && len(r.Directions) > 0:
		c.add("directions", "must be empty for a run that did not start (notStarted)")
	case len(r.Directions) == 0 && r.g0() && r.Purpose != "smoke" && len(r.NotStarted) == 0:
		c.add("directions", "is required in %s", r.Environment)
	}
	uas := setOf(r.UAs, func(u UA) Name { return u.Name })
	calls := setOf(r.Resolved.CallIDs, func(id string) string { return id })
	type key struct {
		callID   string
		from, to Name
	}
	seen, all := map[key]bool{}, setOf(r.Directions, func(d Direction) key { return key{d.CallID, d.From, d.To} })
	for i, d := range r.Directions {
		p := index("directions", i)
		if dup(seen, key{d.CallID, d.From, d.To}) {
			c.add(p, "%q from %s to %s is listed twice", d.CallID, d.From, d.To)
		}
		if !calls[d.CallID] {
			c.add(join(p, "callID"), "%q is not in resolved.callIDs", d.CallID)
		}
		for _, f := range []struct {
			name string
			ua   Name
		}{{"from", d.From}, {"to", d.To}} {
			if !uas[f.ua] {
				c.add(join(p, f.name), "%s is not in uas", f.ua)
			}
		}
		if d.From == d.To {
			c.add(join(p, "to"), "is from too")
		}
		// A call carries RTP both ways.
		if d.From != d.To && !all[key{d.CallID, d.To, d.From}] {
			c.add(p, "%s to %s is listed, but not %s to %s", d.From, d.To, d.To, d.From)
		}
		c.loss(join(p, "loss.senderToRelay"), d.Loss.SenderToRelay)
		c.loss(join(p, "loss.relayToReceiver"), d.Loss.RelayToReceiver)
		c.loss(join(p, "loss.endToEnd"), d.Loss.EndToEnd)
		ssrcs := map[uint32]bool{}
		for j, o := range d.OtherSSRCs {
			q := index(join(p, "otherSSRCs"), j)
			if dup(ssrcs, o.SSRC) {
				c.add(join(q, "ssrc"), "%d is listed twice", o.SSRC)
			}
			if o.Packets <= 0 {
				c.add(join(q, "packets"), "is %d, want a positive count", o.Packets)
			}
			if len(o.Legs) == 0 {
				c.add(join(q, "legs"), "needs at least one leg")
			}
			unique(c, join(q, "legs"), o.Legs)
		}
	}
}

// loss checks which fields one loss count sets together, as the results
// of the rtp package do.
func (c *checker) loss(p string, l LossResult) {
	nonNegative := func(path string, v reflect.Value) {
		for f := range v.Type().Fields() {
			if n := v.FieldByIndex(f.Index); n.Kind() == reflect.Int && n.Int() < 0 {
				name, _ := jsonField(f)
				c.add(join(path, name), "is negative")
			}
		}
	}
	nonNegative(p, reflect.ValueOf(l))
	for _, s := range []struct {
		name string
		side *Side
	}{{"sender", l.Sender}, {"receiver", l.Receiver}} {
		if s.side != nil {
			nonNegative(join(p, s.name), reflect.ValueOf(*s.side))
		}
	}
	if l.Unestimable != "" {
		for _, f := range []struct {
			name string
			bad  bool
		}{
			{"lost", l.Lost != 0}, {"denominator", l.Denominator != 0}, {"extra", l.Extra != 0}, {"segments", l.Segments != 0},
			{"receiverOnly", l.ReceiverOnly}, {"gap", l.Gap != 0}, {"sender", l.Sender != nil}, {"receiver", l.Receiver != nil},
		} {
			if f.bad {
				c.add(join(p, f.name), "is set, but the loss is unestimable")
			}
		}
		return
	}
	// A forged packet in place of a lost one hides the loss from lost but
	// not from receiver.conflicts, so the receiver is always reported.
	if l.Receiver == nil {
		c.add(p, "receiver is required unless the loss is unestimable")
	}
	if l.ReceiverOnly {
		for _, f := range []struct {
			name string
			bad  bool
		}{{"lost", l.Lost != 0}, {"denominator", l.Denominator != 0}, {"extra", l.Extra != 0}, {"sender", l.Sender != nil}} {
			if f.bad {
				c.add(join(p, f.name), "is set, but the count is receiverOnly")
			}
		}
	} else {
		if l.Gap != 0 {
			c.add(join(p, "gap"), "is set, but only a receiverOnly count has a gap")
		}
		if l.Sender == nil {
			c.add(join(p, "sender"), "is required unless the count is receiverOnly")
		}
		if l.Lost > l.Denominator {
			c.add(join(p, "lost"), "is %d, over the denominator %d", l.Lost, l.Denominator)
		}
	}
	// rtp.Compare gives up on any conflicts or duplicates at the sender, and
	// rtp.ReceiverOnly on any conflicts at the receiver.
	if l.Sender != nil && l.Sender.Conflicts > 0 {
		c.add(join(p, "sender.conflicts"), "is %d, but sender conflicts make the loss unestimable", l.Sender.Conflicts)
	}
	if l.Sender != nil && l.Sender.Duplicates > 0 {
		c.add(join(p, "sender.duplicates"), "is %d, but sender duplicates make the loss unestimable", l.Sender.Duplicates)
	}
	if l.ReceiverOnly && l.Receiver != nil && l.Receiver.Conflicts > 0 {
		c.add(join(p, "receiver.conflicts"), "is %d, but receiver conflicts make a receiver-only count unestimable", l.Receiver.Conflicts)
	}
	c.counts(p, l)
}

// counts checks the numbers of an estimable loss count against each other,
// as rtp.Compare and rtp.ReceiverOnly count them. A side's distinct packets
// are its packets less its duplicates.
func (c *checker) counts(p string, l LossResult) {
	for _, s := range []struct {
		name string
		side *Side
	}{{"sender", l.Sender}, {"receiver", l.Receiver}} {
		switch {
		case s.side == nil:
		case s.side.Duplicates > s.side.Packets:
			c.add(join(p, s.name+".duplicates"), "is %d, over the %d packets", s.side.Duplicates, s.side.Packets)
		case s.side.Reordered > s.side.Packets-s.side.Duplicates:
			c.add(join(p, s.name+".reordered"), "is %d, over the %d distinct packets", s.side.Reordered, s.side.Packets-s.side.Duplicates)
		}
	}
	r := l.Receiver
	if r == nil {
		return
	}
	distinct := r.Packets - r.Duplicates
	if l.Extra > distinct {
		c.add(join(p, "extra"), "is %d, over the receiver's %d distinct packets", l.Extra, distinct)
	}
	if r.Conflicts > distinct {
		c.add(join(p, "receiver.conflicts"), "is %d, over the receiver's %d distinct packets", r.Conflicts, distinct)
	}
	switch {
	case l.ReceiverOnly:
		if r.Packets < 1 {
			c.add(join(p, "receiver.packets"), "is %d, but a receiverOnly count has at least one packet", r.Packets)
		}
		if l.Segments < 1 || l.Segments > distinct {
			c.add(join(p, "segments"), "is %d, want 1 to the receiver's %d distinct packets", l.Segments, distinct)
		}
	case l.Sender != nil:
		// Without sender conflicts, each sequence number is one distinct packet.
		if d := l.Sender.Packets - l.Sender.Duplicates; l.Denominator != d {
			c.add(join(p, "denominator"), "is %d, but the sender has %d distinct packets", l.Denominator, d)
		}
		if (l.Segments >= 1) != (l.Denominator >= 1) || l.Segments > l.Denominator {
			c.add(join(p, "segments"), "is %d with a denominator of %d; both are 0, or it is 1 to the denominator", l.Segments, l.Denominator)
		}
		// The receiver has each sender packet that is not lost, and the
		// extra. Each side of the comparison is a difference of counts
		// that are not negative, so neither overflows.
		if nonNeg(l.Denominator, l.Lost, l.Extra, r.Packets, r.Duplicates) && distinct-l.Extra < l.Denominator-l.Lost {
			c.add(join(p, "receiver.packets"), "leaves %d distinct packets less %d extra, under the denominator less lost, %d", distinct, l.Extra, l.Denominator-l.Lost)
		}
	}
}

// nonNeg reports whether no count in n is negative.
func nonNeg(n ...int) bool { return !slices.ContainsFunc(n, func(v int) bool { return v < 0 }) }

// rounding is the error allowed when moving a time to the main timeline.
const rounding = time.Microsecond

// maxEpsilonRelMs bounds epsilonRelMs only to keep it far from the 9.2e12 ms
// at which a time.Duration overflows and the main interval wraps around. A
// VM paused or reverted during the call gives a value of many seconds; that
// run is voided, and its run.json must still be valid.
const maxEpsilonRelMs = 1_000_000_000

// clockName matches the name of a clock, such as CLOCK_REALTIME.
var clockName = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// ruleKinds are the injections that load, delete or replace an nft rule,
// and counterKinds those that record its count in nftCounter.
var (
	ruleKinds    = []InjectionKind{"port-block", "pre-block", "unblock", "half-block"}
	counterKinds = []InjectionKind{"port-block", "pre-block", "half-block"}
)

// injections checks the injected faults and their intervals.
func (c *checker) injections(r *Run) {
	if len(r.NotStarted) > 0 && len(r.Injections) > 0 {
		c.add("injections", "must be empty for a run that did not start (notStarted)")
	}
	n, hosts := 0, r.hosts()
	vms := map[string]bool{}
	for _, k := range r.Build.Kernels {
		if k.Role == "vm" {
			vms[string(k.Host)] = true
		}
	}
	for i, in := range r.Injections {
		p := index("injections", i)
		if in.Kind != "pre-block" {
			n++
		}
		if !hosts[in.Host] {
			c.add(join(p, "host"), "%s is not a host in build.kernels", in.Host)
		}
		name, host, ok := strings.Cut(in.Clock, "@")
		switch {
		case !ok || !clockName.MatchString(name):
			c.add(join(p, "clock"), "%q is not <clock>@<host>", in.Clock)
		case !hosts[Name(host)]:
			c.add(join(p, "clock"), "%q is not a host in build.kernels", host)
		}
		if in.Observer == "nftclock" && r.Build.Tools.Nftclock == "" {
			c.add("build.tools.nftclock", "is required, as %s uses nftclock", p)
		}
		rule, counter := slices.Contains(ruleKinds, in.Kind), slices.Contains(counterKinds, in.Kind)
		for _, f := range []struct {
			name    string
			missing bool
		}{
			{"target", in.Kind == "stop-relay" && in.Target == nil}, {"observer", in.Observer == ""},
			{"rule", rule && in.Rule == ""}, {"nftCounter", counter && in.NFTCounter == nil},
		} {
			if f.missing {
				c.add(join(p, f.name), "is required for %s", in.Kind)
			}
		}
		for _, f := range []struct {
			name string
			set  bool
			kind []InjectionKind
		}{{"rule", in.Rule != "", ruleKinds}, {"nftCounter", in.NFTCounter != nil, counterKinds}, {"target", in.Target != nil, []InjectionKind{"stop-relay"}}} {
			if f.set && !slices.Contains(f.kind, in.Kind) {
				c.add(join(p, f.name), "is only for %v", f.kind)
			}
		}
		if in.NFTCounter != nil && in.NFTCounter.After < in.NFTCounter.Before {
			c.add(join(p, "nftCounter.after"), "is %d, below before %d", in.NFTCounter.After, in.NFTCounter.Before)
		}
		c.fileRef(r, join(p, "readings"), in.Readings, "observer-readings")
		c.interval(p, in, vms[host])
		// The main interval is the VM's widened by epsilonRelMs.
		var extra time.Duration
		if e := in.EpsilonRelMs; e != nil && *e >= 0 && *e <= maxEpsilonRelMs {
			extra = 2 * time.Duration(*e*float64(time.Millisecond))
		}
		for _, f := range []struct {
			name string
			t    *time.Time
		}{{"eMin", in.EMin}, {"eMax", in.EMax}, {"eMinMain", in.EMinMain}, {"eMaxMain", in.EMaxMain}} {
			if f.t != nil {
				c.during(r, join(p, f.name), *f.t, extra)
			}
		}
		// One not accepted records what the runtime said, sense or not.
		if in.FinishedAt != nil && in.FinishedAt.Accepted {
			c.during(r, join(p, "finishedAt.value"), in.FinishedAt.Value, 0)
		}
		c.finishedAt(r, p, in)
	}
	if r.Events.FaultInjections != n {
		c.add("events.faultInjections", "is %d, but %d injections are not pre-block", r.Events.FaultInjections, n)
	}
}

// interval checks [eMin, eMax] and its move to the main timeline. An
// observed injection has all of it; one that was not has no end, and eMin
// is the last reading before the expected effect, if any. onVM says whether
// the clock is a VM's: only such a clock differs from the main timeline's.
func (c *checker) interval(p string, in Injection, onVM bool) {
	empty := in.EpsilonRelEmpty
	switch eps := in.EpsilonRelMs; {
	case empty && !onVM:
		c.add(join(p, "epsilonRelEmpty"), "is only for a clock on a VM")
	case empty && eps != nil:
		c.add(join(p, "epsilonRelEmpty"), "is set, but epsilonRelMs has a value")
	case onVM && eps == nil && !empty:
		c.add(join(p, "epsilonRelMs"), "is required for a clock on a VM, unless epsilonRelEmpty is set")
	case !onVM && eps != nil:
		c.add(join(p, "epsilonRelMs"), "is only for a clock on a VM")
	case eps != nil && *eps < 0:
		c.add(join(p, "epsilonRelMs"), "is negative")
	case eps != nil && *eps > maxEpsilonRelMs:
		c.add(join(p, "epsilonRelMs"), "is %v, over %d ms", *eps, maxEpsilonRelMs)
	}
	for _, f := range []struct {
		name           string
		set, end, main bool
	}{
		{"eMin", in.EMin != nil, false, false}, {"eMinMain", in.EMinMain != nil, false, true},
		{"eMax", in.EMax != nil, true, false}, {"eMaxMain", in.EMaxMain != nil, true, true}, {"widthMs", in.WidthMs != nil, true, true},
	} {
		switch {
		// The bound is not taken from the two ends when they do not
		// intersect, so nothing can be moved to the main timeline.
		case empty && f.main:
			if f.set {
				c.add(join(p, f.name), "is set, but epsilonRelEmpty leaves no bound to move it by")
			}
		case in.Observed && !f.set:
			c.add(join(p, f.name), "is required for an observed injection")
		case !in.Observed && f.set && f.end:
			c.add(join(p, f.name), "is set, but the injection was not observed")
		}
	}
	if in.Observed != (in.NotObservedReason == "") {
		c.add(join(p, "notObservedReason"), "is required exactly when the injection was not observed")
	}
	if in.EMin != nil && in.EMax != nil && in.EMin.After(*in.EMax) {
		c.add(join(p, "eMin"), "is after eMax")
	}
	if in.EMinMain != nil && in.EMaxMain != nil && in.EMinMain.After(*in.EMaxMain) {
		c.add(join(p, "eMinMain"), "is after eMaxMain")
	}
	if in.WidthMs != nil && *in.WidthMs < 0 {
		c.add(join(p, "widthMs"), "is negative")
	}
	if empty {
		return
	}
	var eps time.Duration
	if in.EpsilonRelMs != nil {
		eps = time.Duration(*in.EpsilonRelMs * float64(time.Millisecond))
	}
	near := func(a, b time.Time) bool { return a.Sub(b).Abs() <= rounding }
	for _, f := range []struct {
		name      string
		own, main *time.Time
		shift     time.Duration
	}{{"eMinMain", in.EMin, in.EMinMain, -eps}, {"eMaxMain", in.EMax, in.EMaxMain, eps}} {
		switch {
		case (f.own == nil) != (f.main == nil):
			c.add(join(p, f.name), "is set only on one timeline")
		case f.own != nil && !near(f.own.Add(f.shift), *f.main):
			c.add(join(p, f.name), "is not eMin or eMax moved by epsilonRelMs")
		}
	}
	if in.WidthMs != nil && in.EMinMain != nil && in.EMaxMain != nil {
		// In float64: converting a widthMs too large for a time.Duration
		// gives a value that depends on the machine.
		main := float64(in.EMaxMain.Sub(*in.EMinMain)) / float64(time.Millisecond)
		if math.Abs(*in.WidthMs-main) > float64(rounding)/float64(time.Millisecond) {
			c.add(join(p, "widthMs"), "is not eMaxMain minus eMinMain")
		}
	}
}

// finishedAt checks the container exit record of a stopped relay.
func (c *checker) finishedAt(r *Run, p string, in Injection) {
	if r.g0a() && in.Kind == "stop-relay" {
		if in.FinishedAt == nil {
			c.add(join(p, "finishedAt"), "is required for a G0a stop-relay")
		}
		if in.DiedEvent == nil {
			c.add(join(p, "diedEvent"), "is required for a G0a stop-relay")
		}
	}
	if in.Kind != "stop-relay" {
		if in.FinishedAt != nil {
			c.add(join(p, "finishedAt"), "is only for stop-relay")
		}
		if in.DiedEvent != nil {
			c.add(join(p, "diedEvent"), "is only for stop-relay")
		}
	}
	f := in.FinishedAt
	if f == nil {
		return
	}
	p = join(p, "finishedAt")
	if !f.Accepted {
		if f.Reason == "" {
			c.add(join(p, "reason"), "is required when finishedAt is not accepted")
		}
		return
	}
	if f.ExitCode == -1 {
		c.add(join(p, "exitCode"), "is -1, but finishedAt is accepted")
	}
	if f.Error != "" {
		c.add(join(p, "error"), "is set, but finishedAt is accepted")
	}
	if !f.StartedAt.Before(f.Value) {
		c.add(join(p, "startedAt"), "is not before value, but finishedAt is accepted")
	}
}

// labBridges are the lab's two bridges, lab-media and lab-mgmt; each is
// also the libvirt network of that name.
var labBridges = []string{"lab-media", "lab-mgmt"}

// lab checks the lab files and the bridge netfilter checks.
func (c *checker) lab(r *Run) {
	l := r.Lab
	switch {
	case l == nil && r.Libvirt():
		c.add("lab", "is required in %s", r.Environment)
	case l != nil && !r.Libvirt():
		c.add("lab", "is only for g0b and lab runs")
	}
	if l == nil {
		return
	}
	// Lab media runs and G0b's robustness runs measure under netem; T1, an
	// M01 in G0b and a lab run without calls, such as D11-G1's, do not, nor
	// a robustness run held back before its netem.
	if (r.Environment == "lab" && r.media()) || r.Purpose == "robustness" && len(r.NotStarted) == 0 {
		for _, f := range []struct {
			name string
			id   ID
		}{{"netemCalibration", l.NetemCalibration}, {"tcQdisc", l.TCQdisc}} {
			if f.id == "" {
				c.add(join("lab", f.name), "is required for a run that applies netem")
			}
		}
	}
	if (l.NetemCalibration == "") != (l.TCQdisc == "") {
		c.add("lab", "has one of netemCalibration and tcQdisc; a run that applies netem has both")
	}
	c.fileRef(r, "lab.netemCalibration", l.NetemCalibration, "netem-calibration")
	c.fileRef(r, "lab.tcQdisc", l.TCQdisc, "tc-qdisc")
	c.fileRef(r, "lab.nftRuleset", l.NFTRuleset, "nft-ruleset")
	bn := l.BridgeNetfilter
	c.bridgeCheck(r, "lab.bridgeNetfilter.before", bn.Before)
	if bn.After != nil {
		c.bridgeCheck(r, "lab.bridgeNetfilter.after", *bn.After)
	} else if len(r.NotStarted) == 0 {
		c.add("lab.bridgeNetfilter.after", "is required for a run that started")
	}
	// A module not loaded passes; a failed check stops the run.
	switch reason := setOf(r.NotStarted, reasonKey)["precondition/bridge-netfilter"]; {
	case !bn.Before.OK && !reason:
		c.add("notStarted", "lacks precondition/bridge-netfilter, but the check before the run failed")
	case bn.Before.OK && reason:
		c.add("notStarted", "has precondition/bridge-netfilter, but the check before the run passed")
	}
	if bn.After != nil && bn.After.At.Before(bn.Before.At) {
		c.add("lab.bridgeNetfilter.after.at", "is before before.at")
	}
	if bn.Before.At.After(r.End) {
		c.add("lab.bridgeNetfilter.before.at", "is after the end of the run")
	}
	changed := false
	if bn.After != nil {
		key := func(b BridgeNetfilter) BridgeNetfilter {
			b.At, b.File = time.Time{}, ""
			b.Bridges = slices.SortedFunc(slices.Values(b.Bridges), func(x, y BridgeFlags) int { return strings.Compare(x.Name, y.Name) })
			return b
		}
		changed = !reflect.DeepEqual(key(bn.Before), key(*bn.After))
	}
	if bn.Changed != changed {
		c.add("lab.bridgeNetfilter.changed", "is %v, recomputed %v", bn.Changed, changed)
	}
}

// bridgeCheck checks one bridge netfilter check and recomputes its ok.
func (c *checker) bridgeCheck(r *Run, p string, b BridgeNetfilter) {
	c.fileRef(r, join(p, "file"), b.File, "bridge-netfilter")
	switch {
	case b.BrNetfilterLoaded && b.Global == nil:
		c.add(join(p, "global"), "is required when br_netfilter is loaded")
	case !b.BrNetfilterLoaded && b.Global != nil:
		c.add(join(p, "global"), "is set, but br_netfilter is not loaded")
	}
	var names []string
	ok := !b.BridgeCtRules && (b.Global == nil || *b.Global == NFCall{})
	for _, br := range b.Bridges {
		names = append(names, br.Name)
		ok = ok && br.NFCallIptables == 0 && br.NFCallIp6tables == 0 && br.NFCallArptables == 0
	}
	// An empty list would make "every flag is 0" hold trivially.
	slices.Sort(names)
	if !slices.Equal(names, labBridges) {
		c.add(join(p, "bridges"), "are %v, want %v", names, labBridges)
	}
	if b.OK != ok {
		c.add(join(p, "ok"), "is %v, recomputed %v", b.OK, ok)
	}
}
