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
	for _, d := range r.Directions {
		for _, leg := range []struct {
			name string
			l    runjson.LossResult
		}{{"senderToRelay", d.Loss.SenderToRelay}, {"relayToReceiver", d.Loss.RelayToReceiver}, {"endToEnd", d.Loss.EndToEnd}} {
			p("- %s %s to %s %s: %s", d.CallID, d.From, d.To, leg.name, loss(leg.l))
		}
	}
	p("\n### Cause\n\n%s\n", cause)
	p("### Environment and versions\n\n```text")
	p("Environment: %s", r.Environment)
	p("Test commit %s, analyzer commit %s", r.Commits.Test, r.Commits.Analyzer)
	if r.Commits.Lab != "" {
		p("Lab commit %s", r.Commits.Lab)
	}
	for _, im := range r.Build.Images {
		p("Image %s %s (%s)", im.Name, im.ID, im.Ref)
	}
	t := r.Build.Tools
	tools := []string{"tcpdump " + t.Tcpdump, "libpcap " + t.Libpcap, t.Go, t.ContainerRuntime}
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
	if k := r.Build.Kubernetes; k != nil {
		p("Kubernetes %s, containerd %s, runc %s", k.Version, k.Containerd, k.Runc)
	}
	p("```")
	return b.String()
}

// loss puts lost and receiver conflicts on one line: a relay that forges
// packets in place of lost ones shows only in the conflicts.
func loss(l runjson.LossResult) string {
	var s string
	switch {
	case l.Unestimable != "":
		// Some reasons of the rtp package start with the word already.
		return "unestimable (" + strings.TrimPrefix(l.Unestimable, "unestimable: ") + ")"
	case l.ReceiverOnly:
		s = fmt.Sprintf("receiver only, gap %d", l.Gap)
	default:
		s = fmt.Sprintf("lost %d/%d, extra %d", l.Lost, l.Denominator, l.Extra)
	}
	return s + fmt.Sprintf(", receiver conflicts %d", l.Receiver.Conflicts)
}
