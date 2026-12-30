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

// Command issue-facts drafts the fact fields of a failing-acceptance-case
// issue from the run.json of a formal run whose verdict is FAIL or INVALID.
// People write the rest.
//
// Usage: issue-facts -out DIR -acceptance docs/acceptance.md [-first FIRST.json] [-attempt ATTEMPT.json]... RUN.JSON
//
// It writes DIR/<caseID>-<runID>.md and never overwrites one. The stage
// comes from the case table of docs/acceptance.md, the one with the
// columns Case, Stage and Formal environment, and the run must be in the
// formal environment of the case. FIRST.json is the first run of the case
// that did not pass, if it was not this one. For a FAIL, ATTEMPT.json are
// failing runs of attempts 1 and 2 of the same series, one for each.
//
// The draft copies text from run.json, such as reasons and kernel
// releases, into a public issue. Check it with
// hack/verify-evidence-mask.sh DIR before posting it, as for evidence.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

const usage = "usage: issue-facts -out DIR -acceptance docs/acceptance.md [-first FIRST.json] [-attempt ATTEMPT.json]... RUN.JSON"

// help follows usage for -h.
const help = "Check the draft with hack/verify-evidence-mask.sh DIR before posting it."

// maxSize bounds a run.json. It holds the IDs and hashes of the evidence,
// not the evidence, and the fixtures, with at most one call each, are
// under 18 KB. A file over maxSize is likely the wrong one, such as a pcap.
const maxSize = 4 << 20

// maxTable bounds docs/acceptance.md, which is under 16 KB.
const maxTable = 1 << 20

// failAssumes says what a FAIL draft without -attempt takes on trust.
const failAssumes = "the verdict FAIL assumes that attempts 1 and 2 of the case failed too; issue-facts read only this run, and -attempt would check them"

// maxObserved bounds the lines of Observed result, since a run may have
// thousands of calls, and maxBody is the most characters GitHub takes in
// the body of an issue.
const (
	maxObserved = 40
	maxBody     = 65536
)

// openDraft creates the draft and never overwrites one. A test replaces it
// to make the write or the close fail.
var openDraft = func(path string) (io.WriteCloser, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
}

func main() { os.Exit(cli(os.Args[1:], os.Stdout, os.Stderr)) }

func cli(args []string, stdout, stderr io.Writer) int {
	path, err := runTo(args, stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
		_, _ = fmt.Fprintln(stdout, usage+"\n"+help)
		return 0
	case err != nil:
		_, _ = fmt.Fprintln(stderr, "issue-facts:", err)
		return 1
	}
	_, _ = fmt.Fprintln(stdout, path)
	return 0
}

// runTo drafts the facts of the run.json in args, writes what the draft
// assumes to notes and returns the path of the file it wrote.
func runTo(args []string, notes io.Writer) (string, error) {
	fs := flag.NewFlagSet("issue-facts", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	out := fs.String("out", "", "existing directory to write the draft into")
	table := fs.String("acceptance", "", "docs/acceptance.md, for the stage of the case")
	firstPath := fs.String("first", "", "run.json of the first run that did not pass, if not this one")
	var attempts []string
	fs.Func("attempt", "run.json of a failing run of attempt 1 or 2, for a FAIL", func(p string) error {
		attempts = append(attempts, p)
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	if *out == "" || *table == "" || fs.NArg() != 1 {
		return "", errors.New(usage)
	}
	r, err := read(fs.Arg(0))
	if err != nil {
		return "", err
	}
	if r.Purpose != "formal" {
		return "", fmt.Errorf("%s is a %s run; only formal runs get an issue, and G0 results go to the umbrella issue #36", fs.Arg(0), r.Purpose)
	}
	if r.Role == "diagnostic" {
		return "", fmt.Errorf("%s is a diagnostic rerun of series %d; it sets no verdict, so it gets no issue", fs.Arg(0), r.Diagnoses)
	}
	verdict, cause, err := formFields(*r.Verdict)
	if err != nil {
		return "", err
	}
	if err := setsVerdict(r); err != nil {
		return "", err
	}
	note := ""
	if verdict == "FAIL" && len(attempts) == 0 {
		note = failAssumes
	}
	if err := checkAttempts(r, attempts); err != nil {
		return "", err
	}
	first := r
	if *firstPath != "" {
		if first, err = read(*firstPath); err != nil {
			return "", err
		}
		if err := checkFirst(r, first); err != nil {
			return "", fmt.Errorf("%s: %w", *firstPath, err)
		}
	}
	row, err := caseRow(*table, r.CaseID)
	if err != nil {
		return "", err
	}
	stage := row["Stage"]
	if !slices.Contains([]string{"G1", "G2", "G3", "G4"}, stage) {
		return "", fmt.Errorf("%s gives %s the stage %q; the form has G1 to G4", *table, r.CaseID, stage)
	}
	// Results from other environments do not set a verdict. N03 runs in
	// "lab and external hosts".
	if env := row["Formal environment"]; !slices.Contains(strings.Split(env, " and "), string(r.Environment)) {
		return "", fmt.Errorf("%s ran in %s, but the formal environment of %s is %s, so it sets no verdict", fs.Arg(0), r.Environment, r.CaseID, env)
	}
	text, err := facts(r, first, stage, verdict, cause, note)
	if err != nil {
		return "", err
	}
	path := filepath.Join(*out, fmt.Sprintf("%s-%s.md", r.CaseID, r.RunID))
	draft, err := openDraft(path)
	if err != nil {
		return "", err
	}
	_, err = io.WriteString(draft, text)
	if err = errors.Join(err, draft.Close()); err != nil {
		// A partial draft left behind would make the next attempt fail.
		return "", errors.Join(err, os.Remove(path))
	}
	if note != "" {
		_, _ = fmt.Fprintln(notes, "issue-facts: note:", note)
	}
	return path, nil
}

// readFile reads path, which must be at most limit bytes, the most a
// file of the kind what can be.
func readFile(path string, limit int, what string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read only
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, fmt.Errorf("%s is over %d bytes, too large for %s", path, limit, what)
	}
	return data, nil
}

func read(path string) (runjson.Run, error) {
	data, err := readFile(path, maxSize, "a run.json")
	if err != nil {
		return runjson.Run{}, err
	}
	r, err := runjson.Decode(bytes.NewReader(data))
	if err != nil {
		return runjson.Run{}, fmt.Errorf("%s: %w", path, err)
	}
	return r, nil
}

// checkFirst checks that first can be the first failing run before r.
func checkFirst(r, first runjson.Run) error {
	switch {
	case first.Purpose != "formal":
		return fmt.Errorf("is a %s run, not a formal one", first.Purpose)
	case first.Role == "diagnostic":
		return errors.New("is a diagnostic rerun, which sets no verdict")
	case first.Verdict.Value != "FAIL" && first.Verdict.Value != "INVALID":
		return fmt.Errorf("has the verdict %s, so the case did not fail in it", first.Verdict.Value)
	case r.Verdict.Value == "FAIL" && first.Verdict.Cause == "environment":
		// docs/acceptance.md keeps these apart from failures of the case.
		return errors.New("is INVALID with a failure traced to the environment, so the case did not fail in it")
	case first.CaseID != r.CaseID:
		return fmt.Errorf("is a run of %s, not %s", first.CaseID, r.CaseID)
	case first.Environment != r.Environment:
		return fmt.Errorf("ran in %s, not %s", first.Environment, r.Environment)
	case !first.Start.Before(r.Start):
		return fmt.Errorf("started at %s, not before this run", first.Start.Format(time.RFC3339Nano))
	}
	return nil
}

// checkAttempts checks that paths, if any, are failing runs of attempts 1
// and 2 of r's series, one for each, so that r's case is FAIL.
func checkAttempts(r runjson.Run, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	if r.Verdict.Value != "FAIL" {
		return fmt.Errorf("-attempt is for a FAIL, and the verdict is %s", r.Verdict.Value)
	}
	seen := map[int]bool{}
	for _, p := range paths {
		a, err := read(p)
		if err != nil {
			return err
		}
		switch {
		case a.Purpose != "formal" || a.Role != r.Role:
			err = errors.New("is not a formal round")
		case a.CaseID != r.CaseID || a.Environment != r.Environment || a.Series != r.Series || a.PlanSHA256 != r.PlanSHA256:
			err = fmt.Errorf("is not of series %d of %s in %s with the same plan", r.Series, r.CaseID, r.Environment)
		case a.Attempt != 1 && a.Attempt != 2:
			err = fmt.Errorf("is attempt %d, not 1 or 2", a.Attempt)
		case seen[a.Attempt]:
			err = fmt.Errorf("is attempt %d again", a.Attempt)
		case a.Verdict.Value != "FAIL":
			err = fmt.Errorf("has the verdict %s, so the case is not FAIL", a.Verdict.Value)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		seen[a.Attempt] = true
	}
	if !seen[1] || !seen[2] {
		return errors.New("-attempt needs a run of attempt 1 and one of attempt 2")
	}
	return nil
}

// setsVerdict checks that r is the run that sets the verdict of its case,
// as docs/acceptance.md defines the verdicts: the third for FAIL, since
// all three runs fail, and the rerun of a voided or invalid run for an
// INVALID not traced to the environment. issue-facts sees only r, so for
// FAIL it assumes that attempts 1 and 2 failed too, unless checkAttempts
// read them.
func setsVerdict(r runjson.Run) error {
	voided := func(rr runjson.Rerun) bool { return rr.Category == "void-or-invalid" }
	switch v := r.Verdict; {
	case v.Value == "FAIL" && r.Attempt != 3:
		return fmt.Errorf("a case is FAIL when all three runs fail, and this is attempt %d", r.Attempt)
	case v.Value == "INVALID" && v.Cause != "environment" && !slices.ContainsFunc(r.Reruns, voided):
		return errors.New("a case is INVALID when a run was voided or its injection had no effect, and so was its rerun, but this run replaces no voided or invalid run")
	}
	return nil
}

// formCauses gives the Cause field of the failing-acceptance-case form for
// each verdict and cause of a run that gets an issue. FAIL is one verdict
// whatever its cause, and a failure traced to the environment is INVALID,
// not FAIL, as docs/acceptance.md says.
var formCauses = map[runjson.VerdictValue]map[runjson.Cause]string{
	"FAIL":    {"project": "This project", "upstream": "Upstream", "unknown": "Unknown"},
	"INVALID": {"project": "This project", "upstream": "Upstream", "unknown": "Unknown", "environment": "Environment"},
}

// formFields returns the Verdict and Cause fields for v, or why v gets
// no issue from this form.
func formFields(v runjson.Verdict) (verdict, cause string, err error) {
	switch v.Value {
	case "PASS":
		return "", "", errors.New("the verdict is PASS, which needs no issue")
	case "BLOCKED":
		return "", "", errors.New("the verdict is BLOCKED; file it with the feature request form instead")
	}
	if cause, ok := formCauses[v.Value][v.Cause]; ok {
		return string(v.Value), cause, nil
	}
	return "", "", fmt.Errorf("the verdict is %s with cause %s, which docs/acceptance.md does not have", v.Value, v.Cause)
}

// columns are the columns of the case table that issue-facts reads.
var columns = []string{"Case", "Stage", "Formal environment"}

// caseRow returns the cells of the row of caseID in the case table of
// path, by column name.
func caseRow(path, caseID string) (map[string]string, error) {
	b, err := readFile(path, maxTable, "docs/acceptance.md")
	if err != nil {
		return nil, err
	}
	var header []string // of the table the line is in
	var row map[string]string
	tables := 0
	for line := range strings.Lines(string(b)) {
		cells := tableCells(line)
		switch {
		case cells == nil:
			header = nil
			continue
		case header == nil:
			header = cells
			if caseTable(header) {
				tables++
			}
			continue
		case !caseTable(header):
			continue
		case len(cells) != len(header):
			return nil, fmt.Errorf("%s: a row of the case table has %d cells, not %d", path, len(cells), len(header))
		}
		// The delimiter row never matches. A case may link to its section.
		if linkText(cells[slices.Index(header, "Case")]) != caseID {
			continue
		}
		if row != nil {
			return nil, fmt.Errorf("%s has two rows for %s", path, caseID)
		}
		row = map[string]string{}
		for i, h := range header {
			row[h] = cells[i]
		}
	}
	switch {
	case tables == 0:
		return nil, fmt.Errorf("%s has no table with the columns Case, Stage and Formal environment", path)
	case row == nil:
		return nil, fmt.Errorf("%s has no row for %s", path, caseID)
	}
	return row, nil
}

// linkText returns the text of cell if cell is one Markdown link,
// [text](target), and else cell.
func linkText(cell string) string {
	inner, ok := strings.CutSuffix(cell, ")")
	if !ok || !strings.HasPrefix(inner, "[") {
		return cell
	}
	text, target, ok := strings.Cut(inner[1:], "](")
	if !ok || strings.ContainsAny(target, "()[] ") {
		return cell
	}
	return text
}

// caseTable reports whether a table with header is the case table.
func caseTable(header []string) bool {
	return !slices.ContainsFunc(columns, func(c string) bool { return !slices.Contains(header, c) })
}

// tableCells returns the trimmed cells of a Markdown table row, or nil if
// line is not one.
func tableCells(line string) []string {
	line = strings.TrimSpace(line)
	if len(line) < 2 || line[0] != '|' || line[len(line)-1] != '|' {
		return nil
	}
	cells := strings.Split(line[1:len(line)-1], "|")
	for i, c := range cells {
		cells[i] = strings.TrimSpace(c)
	}
	return cells
}

// facts renders the fact fields under the headings of the issue form, to
// be pasted field by field. Observed result has the reasons and the legs
// that lost or gained packets, had a gap or receiver conflicts, or could
// not be estimated. The form shows Environment and versions as a
// code block, so the draft does not fence it.
// first is the first run of the case that did not pass, r itself if
// none came before; note, if set, is what the draft takes on trust. Text from run.json is code in the Markdown fields,
// and it fails if a string it prints holds a character that could end a
// line or hide text.
func facts(r, first runjson.Run, stage, verdict, cause, note string) (string, error) {
	var b strings.Builder
	var err error
	p := func(format string, args ...any) {
		for _, a := range args {
			if v := reflect.ValueOf(a); v.Kind() == reflect.String && err == nil {
				err = printable(v.String())
			}
		}
		fmt.Fprintf(&b, format+"\n", args...)
	}
	p("<!-- Facts drafted by hack/issue-facts from run.json. Paste each field into the field of the same name in the failing acceptance case form, and write the others. -->\n")
	if note != "" {
		p("<!-- Check before posting: %s. -->\n", note)
	}
	p("### Case\n\n%s\n", r.CaseID)
	p("### Stage\n\n%s\n", stage)
	p("### Verdict\n\n%s\n", verdict)
	p("### Failing since\n")
	p("%s.\n", since(r, first))
	p("### Evidence\n")
	p("TODO: link to the evidence bundle of run %s, attempt %d, started %s.\n", r.RunID, r.Attempt, r.Start.Format(time.RFC3339Nano))
	p("### Observed result\n")
	var observed []string
	for _, reason := range r.Verdict.Reasons {
		observed = append(observed, code(string(reason)))
	}
	for _, d := range r.Directions {
		for _, leg := range []struct {
			name string
			l    runjson.LossResult
		}{{"senderToRelay", d.Loss.SenderToRelay}, {"relayToReceiver", d.Loss.RelayToReceiver}, {"endToEnd", d.Loss.EndToEnd}} {
			if l := leg.l; l.Unestimable != "" || l.Lost > 0 || l.Extra > 0 || l.Gap > 0 || l.Receiver.Conflicts > 0 {
				observed = append(observed, fmt.Sprintf("%s %s to %s %s: %s", code(d.CallID), d.From, d.To, leg.name, loss(l)))
			}
		}
	}
	if n := len(observed) - maxObserved; n > 0 {
		observed = append(observed[:maxObserved], fmt.Sprintf("and %d more, in the evidence bundle", n))
	}
	for _, o := range observed {
		p("- %s", o)
	}
	p("\n### Cause\n\n%s\n", cause)
	p("### Environment and versions\n")
	p("Environment: %s", r.Environment)
	p("Test commit %s%s, analyzer commit %s", r.Commits.Test, dirty(r), r.Commits.Analyzer)
	if r.Commits.Lab != "" {
		p("Lab commit %s", r.Commits.Lab)
	}
	for _, im := range r.Build.Images {
		p("Image %s %s (%s)%s", im.Name, im.ID, im.Ref, built(im))
	}
	t := r.Build.Tools
	tools := []string{"tcpdump " + t.Tcpdump, "libpcap " + t.Libpcap, "Go " + t.Go, "container runtime " + t.ContainerRuntime}
	if t.Pjsua != "" {
		tools = append(tools, "pjsua "+t.Pjsua)
	}
	if t.SIPp != "" {
		tools = append(tools, "SIPp "+t.SIPp)
	}
	p("Tools: %s", strings.Join(tools, ", "))
	for _, k := range r.Build.Kernels {
		p("Kernel %s %s", k.Host, k.Release)
	}
	if pl := r.Build.Platform; pl != nil {
		p("Platform libvirt %s, QEMU %s, CPU %s", pl.Libvirt, pl.QEMU, pl.CPUModel)
	}
	if k := r.Build.Kubernetes; k != nil {
		line := fmt.Sprintf("Kubernetes %s, containerd %s, runc %s", k.Version, k.Containerd, k.Runc)
		for _, c := range []struct{ name, version string }{{"CNI plugins", k.CNIPlugins}, {"Flannel", k.Flannel}, {"Helm chart", k.HelmChart}} {
			if c.version != "" {
				line += ", " + c.name + " " + c.version
			}
		}
		p("%s", line)
		if len(k.FeatureGates) > 0 {
			var gates []string
			for _, g := range slices.Sorted(maps.Keys(k.FeatureGates)) {
				gates = append(gates, fmt.Sprintf("%s=%t", g, k.FeatureGates[g]))
			}
			p("Feature gates %s", strings.Join(gates, ", "))
		}
	}
	if n := utf8.RuneCountInString(b.String()); err == nil && n > maxBody {
		err = fmt.Errorf("the draft has %d characters, and an issue takes at most %d", n, maxBody)
	}
	return b.String(), err
}

// built gives the build inputs of an image we build, which nobody else
// can fetch by its ID.
func built(im runjson.Image) string {
	if !strings.HasPrefix(im.Ref, runjson.OurImages) {
		return ""
	}
	s := ", built from upstream " + im.Upstream.Version
	if im.Upstream.Commit != "" {
		s += " commit " + string(im.Upstream.Commit)
	}
	if im.Upstream.Patch != nil {
		s += " with patch sha256:" + string(im.Upstream.Patch.SHA256)
	}
	if im.Base != "" {
		s += " on " + string(im.Base)
	}
	if a := im.AptSnapshot; a != nil {
		s += fmt.Sprintf(", apt snapshots debian %s and debian-security %s", a.Debian, a.DebianSecurity)
	}
	return s
}

// printable fails if s holds a control or format character, or a line or
// paragraph separator. The first two include CR, NUL and the marks that
// reorder text, and any of them could end a line of the draft, start a
// heading or hide what follows.
func printable(s string) error {
	for _, c := range s {
		if unicode.In(c, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return fmt.Errorf("a draft cannot hold %U, which run.json has in %q", c, s)
		}
	}
	return nil
}

// code puts s in a code span, in which Markdown, HTML and GitHub mentions
// are text. The span's backticks outnumber any run of them in s.
func code(s string) string {
	ticks := "`"
	for strings.Contains(s, ticks) {
		ticks += "`"
	}
	if s == "" || strings.ContainsAny(s[:1], "` ") || strings.ContainsAny(s[len(s)-1:], "` ") {
		s = " " + s + " "
	}
	return ticks + s + ticks
}

// dirty notes a test commit that does not hold all of what ran.
func dirty(r runjson.Run) string {
	if r.Commits.TestDirty {
		return " (worktree had uncommitted changes)"
	}
	return ""
}

// since gives the first run of the case that did not pass. Without
// FIRST.json, that is r only if no run of the case came before it, and
// otherwise the draft says what is missing.
func since(r, first runjson.Run) string {
	s := fmt.Sprintf("Test commit `%s`%s, run %s on %s", first.Commits.Test, dirty(first), first.RunID, first.Start.Format(time.DateOnly))
	switch {
	case first.RunID != r.RunID:
		return s
	case r.Attempt == 1 && len(r.Reruns) == 0:
		return s + ", first seen in this run"
	}
	todo := fmt.Sprintf("TODO: Not given. Run %s is attempt %d of the case", r.RunID, r.Attempt)
	if len(r.Reruns) > 0 {
		ids := make([]string, len(r.Reruns))
		for i, rr := range r.Reruns {
			ids[i] = string(rr.RunID)
		}
		todo += fmt.Sprintf(" and replaces run %s", strings.Join(ids, ", run "))
	}
	if r.Verdict.Value == "FAIL" {
		return todo + ", and FAIL means that the earlier attempts failed too. Draft again with -first and the run.json of the first run that failed"
	}
	if slices.ContainsFunc(r.Reruns, func(rr runjson.Rerun) bool {
		return rr.Category == "void-or-invalid" || rr.Category == "environment"
	}) {
		return todo + ", which did not pass either. Draft again with -first and the run.json of the first run that did not pass"
	}
	// An INVALID run may follow runs that passed, and then it is the first.
	return todo + ". If no earlier run of the case failed or was voided, this run is the first: " + s + ". Otherwise draft again with -first"
}

// loss puts lost and receiver conflicts on one line: a relay that forges
// packets in place of lost ones shows only in the conflicts.
func loss(l runjson.LossResult) string {
	var s string
	switch {
	case l.Unestimable != "":
		// Some reasons of the rtp package start with the word already.
		return "unestimable (" + code(strings.TrimPrefix(l.Unestimable, "unestimable: ")) + ")"
	case l.ReceiverOnly:
		s = fmt.Sprintf("receiver only, gap %d", l.Gap)
	default:
		s = fmt.Sprintf("lost %d/%d, extra %d", l.Lost, l.Denominator, l.Extra)
	}
	return s + fmt.Sprintf(", receiver conflicts %d", l.Receiver.Conflicts)
}
