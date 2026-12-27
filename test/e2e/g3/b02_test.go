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

package g3

import (
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// b02Run is the files of a run whose Relay relay-3 was accepted at 1 s and
// Ready at 3 s, with a probe through it at 4 s, one through relay-2 at
// 64 s and a call from 0 s to 8 s.
func b02Run() map[string]string {
	const added, old = "10.77.0.11:20512", "10.77.0.12:20600"
	line := func(s float64, object string) string {
		return at(s).Format(time.RFC3339Nano) + ` {"type":"MODIFIED","object":` + object + "}\n"
	}
	files := map[string]string{
		"watch-whole": "", "call/until": at(7.98).Format(time.RFC3339Nano) + "\n", "added-media": "10.77.0.11:20512-20767\n",
		"relays-watch.json": line(1, `{"metadata":{"name":"relay-3","uid":"r3","resourceVersion":"1"}}`),
		"claims-watch.json": line(0, `{"metadata":{"name":"c1","uid":"c1","resourceVersion":"1","ownerReferences":[{"uid":"p1"}]},"status":{"allocation":{}}}`) +
			line(2, `{"metadata":{"name":"c3","uid":"c3","resourceVersion":"3","ownerReferences":[{"uid":"p3"}]},"status":{"allocation":{}}}`),
		"pods-watch.json": line(1.5, `{"metadata":{"name":"relay-3","uid":"p3","resourceVersion":"2"}}`) +
			line(3, `{"metadata":{"name":"relay-3","uid":"p3","resourceVersion":"4"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}`),
		"probes.tsv": "1\t" + at(0).Format(time.RFC3339Nano) + "\n2\t" + at(3.5).Format(time.RFC3339Nano) + "\n3\t" + at(63).Format(time.RFC3339Nano) + "\n",
	}
	for dir, c := range map[string]struct {
		a, b, to string
		from     float64
		n        int
	}{"probes/1/": {"ua-c", "ua-d", old, 0.5, 100}, "probes/2/": {"ua-c", "ua-d", added, 4, 100},
		"probes/3/": {"ua-c", "ua-d", old, 64, 100}, "call/": {"ua-a", "ua-b", old, 0, 400}} {
		for _, way := range [][2]string{{c.a, c.b}, {c.b, c.a}} {
			files[dir+way[0]+"/out/rtp-out.tsv"] = packets(at(c.from), c.n, c.to, way[0][3:])
			files[dir+way[1]+"/out/rtp-in.tsv"] = packets(at(c.from), c.n, "10.77.0.20:4000", way[0][3:])
			files[dir+way[0]+"/out/exit-status"] = "0\n"
		}
	}
	return files
}

// B01 judges each arm as B02 does its own: the baseline's block is the one
// its Pod names, and no claim is needed. B01 returns an error for a run
// whose plan, directory and install do not agree on the arm.
func TestB01(t *testing.T) {
	plan := func(arm string) func(map[string]string) {
		return func(f map[string]string) {
			f["plan.json"], f["install.txt"] = `{"arm": "`+arm+`"}`, "g2 seed=7 relays blocks=2\n"
			if arm == "baseline" {
				f["install.txt"] = "g2 seed=7 relays blocks=2 baseline\n"
			}
		}
	}
	install := func(edit func(map[string]string), words string) func(map[string]string) {
		return func(f map[string]string) { edit(f); f["install.txt"] = words }
	}
	named := func(f map[string]string) {
		plan("baseline")(f)
		delete(f, "claims-watch.json")
		f["pods-watch.json"] = strings.ReplaceAll(f["pods-watch.json"], `"uid":"p3",`, `"uid":"p3","annotations":{"dra.voip/block":"b3"},`)
	}
	for _, tc := range []struct {
		name string
		dir  string // the variant's name
		edit func(map[string]string)
		want string // the row that does not hold
		err  bool
	}{
		{"dra", "dra", plan("dra"), "", false},
		{"dra, no claims", "dra", func(f map[string]string) { plan("dra")(f); delete(f, "claims-watch.json") }, "b01-added void", false},
		{"baseline", "baseline", named, "", false},
		{"baseline, no block named", "baseline", func(f map[string]string) {
			named(f)
			f["pods-watch.json"] = strings.ReplaceAll(f["pods-watch.json"], "dra.voip/block", "x")
		}, "b01-added fail", false},
		{"baseline, no Pods", "baseline", func(f map[string]string) { named(f); f["pods-watch.json"] = "" }, "b01-added void b01-first-call void", false},
		{"another arm", "kubevoip", plan("kubevoip"), "", true},
		{"no plan", "dra", func(map[string]string) {}, "", true},
		{"dra in baseline", "baseline", plan("dra"), "", true},
		{"baseline in dra", "dra", named, "", true},
		{"dra, baseline installed", "dra", install(plan("dra"), "g2 baseline\n"), "", true},
		{"baseline, dra installed", "baseline", install(named, "g2\n"), "", true},
		{"install cut before its option", "dra", install(plan("dra"), "g2 relays media-ports=256 blocks=2"), "", true},
		{"empty install", "dra", install(plan("dra"), ""), "", true},
		{"no install", "dra", func(f map[string]string) { plan("dra")(f); delete(f, "install.txt") }, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, files := filepath.Join(t.TempDir(), tc.dir), b02Run()
			tc.edit(files)
			for f, s := range files {
				writeFile(t, filepath.Join(dir, f), s)
			}
			obs, err := B01(dir)
			var got []string
			for _, o := range obs {
				if o.Result != "holds" {
					got = append(got, o.Kind+" "+string(o.Result))
				}
			}
			if strings.Join(got, " ") != tc.want || (err != nil) != tc.err || err == nil && len(obs) != 3 {
				t.Errorf("B01 = %+v, %v; want only %q not to hold, an error %v", obs, err, tc.want, tc.err)
			}
		})
	}
}

func TestB02(t *testing.T) {
	const added, first, kept = "b02-added", "b02-first-call", "b02-call-kept"
	set := func(name, s string) func(map[string]string) { return func(f map[string]string) { f[name] = s } }
	drop := func(name string) func(map[string]string) {
		return func(f map[string]string) { maps.DeleteFunc(f, func(n, _ string) bool { return n == name }) }
	}
	cut := func(name string) func(map[string]string) {
		return func(f map[string]string) { f[name] = f[name][:len(f[name])-9] }
	}
	noReady := func(f map[string]string) {
		f["pods-watch.json"], _, _ = strings.Cut(f["pods-watch.json"], "\n")
		f["pods-watch.json"] += "\n"
	}
	gave := func(s float64) func(map[string]string) { return set("gave-up", at(s).Format(time.RFC3339Nano)+"\n") }
	noBlock := func(f map[string]string) {
		f["claims-watch.json"], _, _ = strings.Cut(f["claims-watch.json"], "\n")
		f["claims-watch.json"] += "\n"
	}
	// over ends the call's logs after n packets each way.
	over := func(n int) func(map[string]string) {
		return func(f map[string]string) {
			for _, l := range []string{"ua-a/out/rtp-in.tsv", "ua-a/out/rtp-out.tsv", "ua-b/out/rtp-in.tsv", "ua-b/out/rtp-out.tsv"} {
				f["call/"+l] = strings.Join(strings.SplitAfter(f["call/"+l], "\n")[:n], "")
			}
		}
	}
	aEnded := set("call/ua-a/out/exit-status", "1\n")
	throughOld := func(f map[string]string) {
		for _, ua := range []string{"ua-c", "ua-d"} {
			f["probes/2/"+ua+"/out/rtp-out.tsv"] = strings.ReplaceAll(f["probes/2/"+ua+"/out/rtp-out.tsv"], "10.77.0.11:20512", "10.77.0.12:20600")
		}
	}
	// probed has n probes after relay-3 was Ready, those past the first two
	// as probe 3, through relay-2.
	probed := func(n int) func(map[string]string) {
		return func(f map[string]string) {
			for i := 4; i < n+2; i++ {
				f["probes.tsv"] += fmt.Sprintf("%d\t%s\n", i, at(63).Format(time.RFC3339Nano))
				for _, l := range []string{"ua-c/out/rtp-in.tsv", "ua-c/out/rtp-out.tsv", "ua-c/out/exit-status", "ua-d/out/rtp-in.tsv", "ua-d/out/rtp-out.tsv", "ua-d/out/exit-status"} {
					f[fmt.Sprintf("probes/%d/%s", i, l)] = f["probes/3/"+l]
				}
			}
		}
	}
	// lastAt has no answer to probe 3, placed s seconds after relay-3 was
	// Ready.
	lastAt := func(s float64) func(map[string]string) {
		return func(f map[string]string) {
			f["probes.tsv"] = strings.Replace(f["probes.tsv"], at(63).Format(time.RFC3339Nano), at(3+s).Format(time.RFC3339Nano), 1)
			for _, l := range []string{"ua-c/out/rtp-in.tsv", "ua-c/out/rtp-out.tsv", "ua-d/out/rtp-in.tsv", "ua-d/out/rtp-out.tsv"} {
				f["probes/3/"+l] = ""
			}
		}
	}
	silent := func(f map[string]string) {
		l := strings.SplitAfter(f["call/ua-b/out/rtp-in.tsv"], "\n")
		f["call/ua-b/out/rtp-in.tsv"] = strings.Join(append(l[:100:100], l[120:]...), "")
	}
	for _, tc := range []struct {
		name  string
		edits []func(map[string]string)
		want  map[string]string // the rows that do not hold
	}{
		{name: "a good run"},
		{"not Ready", []func(map[string]string){noReady, gave(61)}, map[string]string{added: "fail", first: "void"}},
		{"not Ready, a watch that stopped", []func(map[string]string){noReady, gave(61), drop("watch-whole")}, map[string]string{added: "void", first: "void"}},
		{"not Ready, a wait that broke off", []func(map[string]string){noReady, gave(20)}, map[string]string{added: "void", first: "void"}},
		{"a driver stopped after the request", []func(map[string]string){noReady, drop("added-media"), drop("call/until"), over(100), aEnded},
			map[string]string{added: "void", first: "void", kept: "void"}},
		{"a driver stopped before the request", []func(map[string]string){set("relays-watch.json", ""), set("pods-watch.json", ""), set("claims-watch.json", ""),
			drop("call/until"), over(20), aEnded}, map[string]string{added: "void", first: "void", kept: "void"}},
		{"Ready, a watch that stopped later", []func(map[string]string){drop("watch-whole")}, nil},
		{"no block", []func(map[string]string){noBlock}, map[string]string{added: "fail"}},
		{"no block, not Ready", []func(map[string]string){noBlock, noReady, gave(61)}, map[string]string{added: "fail", first: "void"}},
		{"an empty watch of claims", []func(map[string]string){set("claims-watch.json", "")}, map[string]string{added: "void"}},
		{"an empty watch of Pods", []func(map[string]string){set("pods-watch.json", ""), gave(61)}, map[string]string{added: "void", first: "void"}},
		{"no request seen", []func(map[string]string){set("relays-watch.json", "")}, map[string]string{added: "void", first: "void", kept: "void"}},
		{"no request seen, the call ended early", []func(map[string]string){set("relays-watch.json", ""), set("call/ua-a/out/exit-status", "1\n")},
			map[string]string{added: "void", first: "void", kept: "void"}},
		{"30 probes, none through relay-3", []func(map[string]string){throughOld, probed(30)}, map[string]string{first: "fail"}},
		{"29 probes, none through relay-3", []func(map[string]string){throughOld, probed(29)}, map[string]string{first: "void"}},
		{"30 probes, one before Ready, none through relay-3", []func(map[string]string){throughOld, probed(30), func(f map[string]string) {
			f["probes.tsv"] = strings.Replace(f["probes.tsv"], at(3.5).Format(time.RFC3339Nano), at(2.5).Format(time.RFC3339Nano), 1)
		}}, map[string]string{first: "void"}},
		{"few probes in 10 minutes, none through relay-3", []func(map[string]string){throughOld, lastAt(600)}, map[string]string{first: "fail"}},
		{"few probes in less, none through relay-3", []func(map[string]string){throughOld, lastAt(599)}, map[string]string{first: "void"}},
		{"30 probes, one through relay-3", []func(map[string]string){probed(30)}, nil},
		{"one way through relay-3", []func(map[string]string){probed(30), func(f map[string]string) {
			f["probes/2/ua-d/out/rtp-out.tsv"] = strings.ReplaceAll(f["probes/2/ua-d/out/rtp-out.tsv"], "10.77.0.11:20512", "10.77.0.12:20600")
		}}, map[string]string{first: "fail"}},
		{"none after the request, one before", []func(map[string]string){throughOld, probed(30), func(f map[string]string) {
			for _, ua := range []string{"ua-c", "ua-d"} {
				f["probes/1/"+ua+"/out/rtp-out.tsv"] = strings.ReplaceAll(f["probes/1/"+ua+"/out/rtp-out.tsv"], "10.77.0.12:20600", "10.77.0.11:20512")
			}
		}}, map[string]string{first: "fail"}},
		{"none through relay-3, but for a short time", []func(map[string]string){throughOld, func(f map[string]string) {
			f["probes.tsv"] = strings.Join(strings.SplitAfter(f["probes.tsv"], "\n")[:2], "")
		}}, map[string]string{first: "void"}},
		{"no probe through relay-3, one not whole", []func(map[string]string){throughOld, probed(30), cut("probes/2/ua-c/out/rtp-in.tsv")}, map[string]string{first: "void"}},
		{"no probe through relay-3, one before the request not whole", []func(map[string]string){throughOld, probed(30), cut("probes/1/ua-c/out/rtp-in.tsv")},
			map[string]string{first: "fail"}},
		{"no probe through relay-3, a list with a cut line", []func(map[string]string){throughOld, probed(30), func(f map[string]string) { f["probes.tsv"] += "4" }},
			map[string]string{first: "void"}},
		{"a probe through relay-3, one not whole", []func(map[string]string){cut("probes/3/ua-c/out/rtp-in.tsv")}, nil},
		{"no probe after Ready", []func(map[string]string){set("probes.tsv", "1\t"+at(0).Format(time.RFC3339Nano)+"\n")}, map[string]string{first: "void"}},
		{"an empty list of probes", []func(map[string]string){set("probes.tsv", "")}, map[string]string{first: "void"}},
		{"no address of relay-3", []func(map[string]string){drop("added-media")}, map[string]string{first: "void"}},
		{"a gap in the call", []func(map[string]string){silent}, map[string]string{kept: "fail"}},
		{"a gap in the call, the other way's log cut", []func(map[string]string){silent, cut("call/ua-a/out/rtp-in.tsv")}, map[string]string{kept: "fail"}},
		{"a gap in the call, the watch of Pods cut", []func(map[string]string){silent, cut("pods-watch.json")},
			map[string]string{added: "void", first: "void", kept: "fail"}},
		{"a gap in the call, the watch of claims cut", []func(map[string]string){silent, cut("claims-watch.json")}, map[string]string{added: "void", kept: "fail"}},
		{"the call's log cut", []func(map[string]string){cut("call/ua-a/out/rtp-in.tsv")}, map[string]string{kept: "void"}},
		{"a call that ended early", []func(map[string]string){set("call/ua-b/out/exit-status", "1\n")}, map[string]string{kept: "fail"}},
		{"a call that ended early, logs whole", []func(map[string]string){over(60)}, map[string]string{kept: "fail"}},
		{"a call that ended before the request", []func(map[string]string){over(30), aEnded}, map[string]string{kept: "void"}},
		{"a UA's log that lacks a line", []func(map[string]string){set("call/ua-b/out/exit-status", "3\n")}, map[string]string{kept: "void"}},
		{"no time when the call was to end", []func(map[string]string){drop("call/until")}, map[string]string{kept: "void"}},
		{"no such time, a gap", []func(map[string]string){drop("call/until"), silent}, map[string]string{kept: "fail"}},
		{"no exit status", []func(map[string]string){drop("call/ua-b/out/exit-status")}, map[string]string{kept: "void"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, files := t.TempDir(), b02Run()
			for _, edit := range tc.edits {
				edit(files)
			}
			for f, s := range files {
				writeFile(t, filepath.Join(dir, f), s)
			}
			obs, err := B02(dir)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, o := range obs {
				if o.Result != "holds" {
					got[o.Kind] = string(o.Result)
				}
			}
			if len(obs) != 3 || fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("B02 = %+v, want 3 rows and only %v not to hold", obs, tc.want)
			}
		})
	}
}
