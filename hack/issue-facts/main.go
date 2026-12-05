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
// Usage: issue-facts -out DIR RUN.JSON
//
// It writes DIR/<caseID>-<runID>.md and never overwrites one.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// openDraft creates the draft and never overwrites one. A test replaces it
// to make the write or the close fail.
var openDraft = func(path string) (io.WriteCloser, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
}

func main() {
	path, err := run(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "issue-facts:", err)
		os.Exit(1)
	}
	fmt.Println(path)
}

// run drafts the facts of the run.json in args and returns the path of
// the file it wrote.
func run(args []string) (string, error) {
	fs := flag.NewFlagSet("issue-facts", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	out := fs.String("out", "", "existing directory to write the draft into")
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	if *out == "" || fs.NArg() != 1 {
		return "", errors.New("usage: issue-facts -out DIR RUN.JSON")
	}
	f, err := os.Open(fs.Arg(0))
	if err != nil {
		return "", err
	}
	r, err := runjson.Decode(f)
	_ = f.Close() // read only
	if err != nil {
		return "", fmt.Errorf("%s: %w", fs.Arg(0), err)
	}
	if r.Purpose != "formal" {
		return "", fmt.Errorf("%s is a %s run; only formal runs get an issue, and G0 results go to the umbrella issue #36", fs.Arg(0), r.Purpose)
	}
	verdict, cause, err := formFields(*r.Verdict)
	if err != nil {
		return "", err
	}
	path := filepath.Join(*out, fmt.Sprintf("%s-%s.md", r.CaseID, r.RunID))
	draft, err := openDraft(path)
	if err != nil {
		return "", err
	}
	_, err = io.WriteString(draft, facts(r, verdict, cause))
	if err = errors.Join(err, draft.Close()); err != nil {
		// A partial draft left behind would make the next attempt fail.
		return "", errors.Join(err, os.Remove(path))
	}
	return path, nil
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

// facts renders the fact fields under the headings of the issue form.
func facts(r runjson.Run, verdict, cause string) string {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	p("<!-- Facts drafted by hack/issue-facts from run.json. Write the other fields. -->\n")
	p("### Case\n\n%s\n", r.CaseID)
	p("### Verdict\n\n%s\n", verdict)
	p("### Failing since\n")
	p("Test commit `%s`. Run %s, attempt %d, started %s.\n", r.Commits.Test, r.RunID, r.Attempt, r.Start.Format(time.RFC3339Nano))
	p("### Observed result\n")
	for _, reason := range r.Verdict.Reasons {
		p("- %s", reason)
	}
	p("\n### Cause\n\n%s", cause)
	return b.String()
}
