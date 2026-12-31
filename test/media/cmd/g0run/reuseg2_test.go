//go:build g0a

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
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/config/kamailio"
)

// strictFlags matches the flags that every rtpengine_offer and
// rtpengine_answer of g2.cfg starts from with WITH_STRICT_SOURCE, which the
// chart defines, and without other options. latchingFlags matches what
// WITH_PORT_LATCHING, which it defines too, adds to them.
var (
	strictFlags   = regexp.MustCompile(`(?m)^#!ifdef WITH_STRICT_SOURCE\n(?:#.*\n)*modparam\("pv", "shvset", "ngf=s:([^"]*)"\)`)
	latchingFlags = regexp.MustCompile(`(?m)^#!ifdef WITH_PORT_LATCHING\n(?:\t#.*\n)*\t\$shv\(ngf\) = \$shv\(ngf\) \+ "([^"]*)";`)
)

// g2Flags returns those flags without replace-origin, which the G0a config
// sets itself.
func g2Flags(t *testing.T) []string {
	t.Helper()
	strict, latching := strictFlags.FindStringSubmatch(string(kamailio.G2)), latchingFlags.FindStringSubmatch(string(kamailio.G2))
	if strict == nil || latching == nil {
		t.Fatalf("g2.cfg sets %q under WITH_STRICT_SOURCE and adds %q under WITH_PORT_LATCHING, want flags of both", strict, latching)
	}
	return slices.DeleteFunc(strings.Fields(strict[1]+latching[1]), func(s string) bool { return s == "replace-origin" })
}

// TestReuseG2Flags runs g0run reuse, about ten minutes, with g2.cfg's
// flags: once the relay has the later UA's first packet on the port that
// an earlier call's callee still sends to, it sends none of that callee's
// packets on, and the later call carries its own media both ways. The
// packets it sends on before that depend on timing, so they are logged,
// not judged. It needs the images and _output/bin/nftclock that make
// smoke-g0a builds, and a go test -timeout over 15 minutes.
func TestReuseG2Flags(t *testing.T) {
	flags := g2Flags(t)
	t.Logf("g2.cfg's flags %q", flags)
	// The build records are read from the repository root.
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	code, stdout, stderr := run2("reuse", "-out-root", t.TempDir(), "-offer", strings.Join(flags, " "), "-answer", strings.Join(flags, " "))
	dir, out, _ := strings.Cut(stdout, "\n")
	t.Logf("run directory %s", dir)
	var r reuseOut
	if err := json.Unmarshal([]byte(out), &r); code != 0 || err != nil {
		t.Fatalf("g0run reuse exit %d, %v\nstderr:\n%s", code, err, stderr)
	}
	t.Logf("%d of the old callee's packets reached its port, %d went on to the later call, %d after the later UA's first packet at %v; "+
		"the later UAs got %v packets of their own", r.Stale, r.Forwarded, r.ForwardedAfter, r.Learned, r.LaterMedia)
	if r.NotCovered != "" {
		t.Fatalf("not covered: %s", r.NotCovered)
	}
	if r.Learned.IsZero() || r.ForwardedAfter > 0 {
		t.Errorf("the relay sent %d of the old callee's packets on after the later UA's first packet at %v; want none, after such a packet",
			r.ForwardedAfter, r.Learned)
	}
	if slices.Contains(r.LaterMedia, 0) {
		t.Errorf("the later UAs got %v packets of their own call; want some both ways", r.LaterMedia)
	}
}
