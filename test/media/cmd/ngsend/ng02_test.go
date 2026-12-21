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
	"strings"
	"testing"
	"time"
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
	reqs, err := readRequests(bytes.NewReader(template(t)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	var nonce string
	for i, r := range reqs {
		names = append(names, r.name)
		if r.at != time.Duration(i)*200*time.Millisecond {
			t.Errorf("request %s at %v, want %v", r.name, r.at, time.Duration(i)*200*time.Millisecond)
		}
		var call string
		for _, e := range r.entries {
			if e.key == "call-id" && call == "" {
				call = e.val.(string)
			}
		}
		n := strings.TrimPrefix(call, "ng02-"+r.name+"-")
		if nonce == "" {
			nonce = n
		}
		if !strings.HasPrefix(call, "ng02-"+r.name+"-") || n != nonce || len(n) != 8 {
			t.Errorf("request %s has call-id %q, want ng02-%s- and the nonce of the others", r.name, call, r.name)
		}
	}
	if got := fmt.Sprint(names); got != "[1 2 3 4 5 6 7 8 9 11]" {
		t.Errorf("requests %s, want 1 to 9 and 11", got)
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
