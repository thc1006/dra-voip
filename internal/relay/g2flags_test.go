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

package relay

import (
	"maps"
	"net"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
)

// withDefines is cfg as Kamailio reads it with the names in on defined.
func withDefines(cfg string, on map[string]bool) string {
	var b strings.Builder
	// Whether the lines of each open block are read.
	var read []bool
	reading := func() bool { return !slices.Contains(read, false) }
	for l := range strings.Lines(cfg) {
		switch f := strings.Fields(l); {
		case len(f) == 2 && f[0] == "#!ifdef":
			read = append(read, on[f[1]])
		case len(f) == 2 && f[0] == "#!ifndef":
			read = append(read, !on[f[1]])
		case len(f) == 1 && f[0] == "#!else":
			read[len(read)-1] = !read[len(read)-1]
		case len(f) == 1 && f[0] == "#!endif":
			read = read[:len(read)-1]
		case reading():
			b.WriteString(l)
		}
	}
	return b.String()
}

var (
	// The defines, and the lines that the test reads under them.
	cfgRead    = regexp.MustCompile(`(?m)^(#!|.*(rtpengine_|\$var\(\w+\) = "|\$var\(leg\)|ngf)).*\n`)
	cfgDefine  = regexp.MustCompile(`(?m)^#!ifn?def (\w+)$`)
	cfgCall    = regexp.MustCompile(`rtpengine_(offer|answer|query|delete)\("([^"]*)"\)`)
	cfgVar     = regexp.MustCompile(`^\$var\((\w+)\)$`)
	cfgNGF     = regexp.MustCompile(`modparam\("pv", "shvset", "ngf=s:([^"]*)"\)`)
	cfgNGFMore = regexp.MustCompile(`\$shv\(ngf\) = \$shv\(ngf\) \+ "([^"]*)";`)
	cfgRecord  = regexp.MustCompile(`\$var\(leg\) = \$_s\(\$var\(v\):\$var\(kind\):\$var\(who\):\$var\(lft\):\$var\(ltt\):1:([^:]*):`)
	moduleWord = regexp.MustCompile(`^(directional|to-tag|via-branch|internal|external|force-answer|repacketize|AVP|AVPF|RTP|SRTP|DTLS|RTP/AVPF?|RTP/SAVPF?|UDP/TLS/RTP/SAVPF?)$`)
)

// TestEpochGateG2Flags reads each rtpengine call of g2.cfg under every
// combination of its defines, and sends the gate the NG request that
// Kamailio 6.1.6 makes of the call's flags: words with = become keys, of
// which via-branch gets a tm branch, those starting replace- and SDES- go
// into their lists, the module reads some words itself, and every other
// word goes into flags. The gate must take each, so that a flag or key
// added to g2.cfg cannot be refused unnoticed.
func TestEpochGateG2Flags(t *testing.T) {
	cfg := string(kamailio.G2)
	var defines []string
	for _, m := range cfgDefine.FindAllStringSubmatch(cfg, -1) {
		if !slices.Contains(defines, m[1]) {
			defines = append(defines, m[1])
		}
	}
	gateSide, backend := net.Pipe()
	t.Cleanup(func() { _ = backend.Close() })
	g := testEpochGate(t, gateSide)
	calls := len(cfgCall.FindAllString(cfg, -1))
	cfg = strings.Join(cfgRead.FindAllString(cfg, -1), "")
	if n := len(cfgCall.FindAllString(cfg, -1)); n != calls {
		t.Fatalf("%d of the %d calls of g2.cfg are on the lines this test reads", n, calls)
	}
	checked, seen := map[string]bool{}, map[string]bool{}
	for mask := range 1 << len(defines) {
		on := map[string]bool{}
		for i, d := range defines {
			on[d] = mask&(1<<i) != 0
		}
		text := withDefines(cfg, on)
		if seen[text] {
			continue
		}
		seen[text] = true
		// $shv(ngf), the last value set wins and mod-init may add to it, alone,
		// in a sum and in a string.
		if ms := cfgNGF.FindAllStringSubmatch(text, -1); ms != nil {
			ngf := ms[len(ms)-1][1]
			if m := cfgNGFMore.FindStringSubmatch(text); m != nil {
				ngf += m[1]
			}
			text = strings.NewReplacer(`= $shv(ngf);`, `= "`+ngf+`";`, `$shv(ngf) + "`, `"`+ngf, `" + $shv(ngf)`, ngf+`"`, `$shv(ngf)`, ngf).Replace(text)
		}
		// The values a $var takes: its literal assignments, and the flags of
		// the exchange record that route LEG writes for $var(fl).
		values := func(name string) []string {
			var vs []string
			for _, m := range regexp.MustCompile(`\$var\(`+name+`\) = "([^"]*)";`).FindAllStringSubmatch(text, -1) {
				vs = append(vs, m[1])
			}
			if m := cfgRecord.FindStringSubmatch(text); name == "fl" && m != nil {
				vs = append(vs, m[1])
			}
			if len(vs) == 0 {
				t.Fatalf("defines %v: no value of $var(%s) to read", on, name)
			}
			return vs
		}
		for _, call := range cfgCall.FindAllStringSubmatch(text, -1) {
			words := []string{""}
			for _, w := range strings.Fields(call[2]) {
				var alts []string
				if m := cfgVar.FindStringSubmatch(w); m != nil {
					alts = values(m[1])
				} else {
					alts = []string{w}
				}
				var next []string
				for _, prefix := range words {
					for _, a := range alts {
						next = append(next, strings.TrimSpace(prefix+" "+a))
					}
				}
				words = next
			}
			for _, ws := range words {
				req := dict{{"command", call[1]}, {"call-id", "c1"}, {"from-tag", "f1"},
					{"dra-proto", "2"}, {"dra-claim-uid", claimUID}, {"dra-relay-epoch", testEpoch}, {"dra-request-id", "r1"}}
				var flags, replace, sdes []any
				for _, w := range strings.Fields(ws) {
					k, v, isKey := strings.Cut(w, "=")
					switch {
					// The module puts a tm branch in via-branch, whatever g2.cfg selects.
					case k == "via-branch":
						req = withKey(req, k, testBranch)
					// The request's own values stand in for g2.cfg's variables.
					case isKey && !slices.Contains([]string{"dra-proto", "dra-claim-uid", "dra-relay-epoch", "dra-request-id"}, k):
						req = withKey(req, k, v)
					case isKey, moduleWord.MatchString(w):
					case strings.HasPrefix(w, "replace-"):
						replace = append(replace, strings.TrimPrefix(w, "replace-"))
					case strings.HasPrefix(w, "SDES-"):
						sdes = append(sdes, strings.TrimPrefix(w, "SDES-"))
					default:
						flags = append(flags, w)
					}
				}
				for key, l := range map[string][]any{"flags": flags, "replace": replace, "SDES": sdes} {
					if l != nil {
						req = append(req, entry{key, l})
					}
				}
				checked[call[1]+":"+ws] = true
				if _, _, _, err := g.check(req); err != nil {
					t.Errorf("defines %v: rtpengine_%s(%q) as %v: %v", on, call[1], ws, req, err)
				}
			}
		}
	}
	t.Logf("%d defines, %d requests: %v", len(defines), len(checked), slices.Sorted(maps.Keys(checked)))
}

// unofferedFor is twice the delmax that g2.cfg sets, in ms.
func TestUnofferedForDelmax(t *testing.T) {
	m := regexp.MustCompile(`(?m)^modparam\("pv", "shvset", "delmax=i:([0-9]+)"\)$`).FindAllSubmatch(kamailio.G2, -1)
	if len(m) != 1 {
		t.Fatalf("g2.cfg sets delmax %d times, want once", len(m))
	}
	ms, err := time.ParseDuration(string(m[0][1]) + "ms")
	if err != nil || unofferedFor != 2*ms {
		t.Errorf("unofferedFor %v, delmax %v, %v; want twice delmax", unofferedFor, ms, err)
	}
}
