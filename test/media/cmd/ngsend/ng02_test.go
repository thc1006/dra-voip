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

package main

import (
	"bytes"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const otherEpoch = "fedcba9876543210fedcba9876543210"

// template runs ngsend -template ng02 for claim-r and epoch, with claim-r2
// and otherEpoch as the other relay, and returns its requests file.
func template(t *testing.T) []byte {
	t.Helper()
	var out bytes.Buffer
	args := []string{"-template", "ng02", "-claim", "claim-r", "-epoch", epoch, "-other-claim", "claim-r2", "-other-epoch", otherEpoch}
	if code := run(t.Context(), args, &out, io.Discard); code != 0 {
		t.Fatalf("ngsend %q = %d", args, code)
	}
	return out.Bytes()
}

func TestNG02Template(t *testing.T) {
	out := template(t)
	m := regexp.MustCompile(`"ng02-1-([0-9a-f]{8})"`).FindSubmatch(out)
	if m == nil {
		t.Fatalf("no nonce of 8 hex digits in request 1's call-id:\n%s", out)
	}
	nonce := string(m[1])
	reqs, err := readRequests(bytes.NewReader(bytes.ReplaceAll(out, []byte("-"+nonce), []byte("-X"))))
	if err != nil {
		t.Fatal(err)
	}
	// E is the gate's epoch, O the other relay's, X the nonce.
	want := []string{
		"1 0s command=offer call-id=ng02-1-X from-tag=ng02 dra-proto=2 dra-claim-uid=claim-r dra-relay-epoch=E",
		"2 200ms command=offer call-id=ng02-2-X from-tag=ng02 dra-proto=2 dra-relay-epoch=E dra-request-id=ng02-2-X",
		"3 400ms command=offer call-id=ng02-3-X from-tag=ng02 dra-proto=2 dra-claim-uid=claim-r dra-request-id=ng02-3-X",
		"4 600ms command=offer call-id=ng02-4-X from-tag=ng02 dra-claim-uid=claim-r dra-relay-epoch=E dra-request-id=ng02-4-X",
		"5 800ms command=offer call-id=ng02-5-X from-tag=ng02 dra-proto=2 dra-claim-uid=claim-r dra-relay-epoch=E dra-request-id=ng02-5-X dra-request-id=again",
		"6 1s command=offer call-id=ng02-6-X from-tag=ng02 dra-proto=2 dra-claim-uid=claim-r dra-relay-epoch=E dra-request-id=ng02-6-X dra-relay-epoch=O",
		"7 1.2s command=offer call-id=ng02-7-X from-tag=ng02 dra-proto=2 dra-claim-uid=claim-r dra-relay-epoch=E dra-request-id=ng02-7-X call-id=again",
		"8 1.4s command=offer call-id=ng02-8-X from-tag=ng02 dra-proto=3 dra-claim-uid=claim-r dra-relay-epoch=E dra-request-id=ng02-8-X",
		"9 1.6s command=offer call-id=ng02-9-X from-tag=ng02 dra-proto=2 dra-claim-uid=claim-r dra-relay-epoch=O dra-request-id=ng02-9-X",
		"11 1.8s command=offer call-id=ng02-11-X from-tag=ng02 dra-proto=2 dra-claim-uid=claim-r2 dra-relay-epoch=O dra-request-id=ng02-11-X",
	}
	var got []string
	mask := strings.NewReplacer(epoch, "E", otherEpoch, "O")
	for _, r := range reqs {
		s := r.name + " " + r.at.String()
		for _, e := range r.entries {
			s += fmt.Sprintf(" %s=%v", e.key, e.val)
		}
		got = append(got, mask.Replace(s))
	}
	if !slices.Equal(got, want) {
		t.Errorf("requests:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if b := template(t); bytes.Contains(b, []byte(nonce)) {
		t.Errorf("a second run reused the nonce %s", nonce)
	}
}

func TestNG02TemplateUsage(t *testing.T) {
	for _, args := range [][]string{
		{"-template", "ng03", "-claim", "c", "-epoch", epoch, "-other-claim", "c2", "-other-epoch", otherEpoch},
		{"-template", "ng02", "-claim", "c", "-epoch", epoch, "-other-epoch", otherEpoch},
		{"-template", "ng02", "-claim", "c", "-epoch", epoch, "-other-claim", "c2", "-other-epoch", "x"},
		{"-template", "ng02", "-claim", "c", "-epoch", "x", "-other-claim", "c2", "-other-epoch", otherEpoch},
		{"-template", "ng02", "-claim", "c", "-epoch", epoch, "-other-claim", "c", "-other-epoch", otherEpoch},
		{"-template", "ng02", "-claim", "c", "-epoch", epoch, "-other-claim", "c2", "-other-epoch", epoch},
		{"-template", "ng02", "-ng", "127.0.0.1:1", "-claim", "c", "-epoch", epoch, "-other-claim", "c2", "-other-epoch", otherEpoch},
		{"-template", "ng02", "-requests", "r.jsonl", "-claim", "c", "-epoch", epoch, "-other-claim", "c2", "-other-epoch", otherEpoch},
		{"-template", "ng02", "-replay", "r.pcap", "-claim", "c", "-epoch", epoch, "-other-claim", "c2", "-other-epoch", otherEpoch},
	} {
		var out bytes.Buffer
		if code := run(t.Context(), args, &out, io.Discard); code != 2 || out.Len() > 0 {
			t.Errorf("ngsend %q = %d, wrote %q; want 2 and nothing", args, code, out.String())
		}
	}
}
