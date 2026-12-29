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
	"slices"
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
		"plan.json": `{"arm": "dra"}`, "install.txt": "g2 seed=7 relays blocks=2\n",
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
	t.Parallel()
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
		{"no plan", "dra", func(f map[string]string) { delete(f, "plan.json") }, "", true},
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
	t.Parallel()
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
	const aOut, aIn, bOut, bIn = "ua-a/out/rtp-out.tsv", "ua-a/out/rtp-in.tsv", "ua-b/out/rtp-out.tsv", "ua-b/out/rtp-in.tsv"
	// late gives the packets of a log of the call from from up to to the time
	// of packet to, as when they were sent or read at once after a stop.
	late := func(log string, from, to int) func(map[string]string) {
		return func(f map[string]string) {
			l := strings.SplitAfter(f["call/"+log], "\n")
			at, _, _ := strings.Cut(l[to], "\t")
			for i := from; i < to; i++ {
				_, rest, _ := strings.Cut(l[i], "\t")
				l[i] = at + "\t" + rest
			}
			f["call/"+log] = strings.Join(l, "")
		}
	}
	lost := func(log string, from, to int) func(map[string]string) {
		return func(f map[string]string) {
			l := strings.SplitAfter(f["call/"+log], "\n")
			f["call/"+log] = strings.Join(append(l[:from:from], l[to:]...), "")
		}
	}
	// ahead sets the clock of a log of the call 90 ms ahead.
	ahead := func(log string) func(map[string]string) {
		return func(f map[string]string) {
			var b strings.Builder
			for l := range strings.Lines(f["call/"+log]) {
				s, rest, _ := strings.Cut(l, "\t")
				at, _ := time.Parse(time.RFC3339Nano, s)
				b.WriteString(at.Add(90*time.Millisecond).Format(time.RFC3339Nano) + "\t" + rest)
			}
			f["call/"+log] = b.String()
		}
	}
	// swapped has packet 100 come 400 ms late, after 101 and before 120.
	swapped := func(f map[string]string) {
		l := strings.SplitAfter(f["call/"+bIn], "\n")
		at, _, _ := strings.Cut(l[120], "\t")
		_, rest, _ := strings.Cut(l[100], "\t")
		f["call/"+bIn] = strings.Join(slices.Concat(l[:100], l[101:102], []string{at + "\t" + rest}, l[120:]), "")
	}
	// batches has ua-a run only once each 100 ms, for 1.4 s.
	batches := func(f map[string]string) {
		for i := 100; i < 170; i += 5 {
			late(aOut, i, i+4)(f)
		}
	}
	anew := func(f map[string]string) {
		l := strings.SplitAfter(f["call/"+aOut], "\n")
		l[120] = strings.Replace(l[120], "\tfalse\t", "\ttrue\t", 1)
		f["call/"+aOut] = strings.Join(append(l[:100:100], l[120:]...), "")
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
		// A stop of 20 packets makes a gap of 420 ms.
		{"ua-a stopped", []func(map[string]string){late(aOut, 100, 120), late(bIn, 100, 120), late(aIn, 100, 120)}, map[string]string{kept: "void"}},
		{"ua-a stopped for less than the limit", []func(map[string]string){late(aOut, 100, 110), late(bIn, 100, 110), late(aIn, 100, 110)}, nil},
		{"ua-b stopped, and read all of it after", []func(map[string]string){late(bOut, 100, 120), late(bIn, 100, 120), late(aIn, 100, 120)}, map[string]string{kept: "void"}},
		{"ua-b stopped, and what was sent was lost", []func(map[string]string){late(bOut, 100, 120), late(aIn, 100, 120), silent}, map[string]string{kept: "fail"}},
		{"the network held both ways", []func(map[string]string){late(bIn, 100, 120), late(aIn, 100, 120)}, map[string]string{kept: "fail"}},
		{"the network lost both ways", []func(map[string]string){silent, lost(aIn, 100, 120)}, map[string]string{kept: "fail"}},
		{"ua-a stopped for a part of the gap", []func(map[string]string){late(aOut, 100, 105), silent}, map[string]string{kept: "fail"}},
		{"ua-a stopped, and a shorter gap later", []func(map[string]string){late(aOut, 100, 130), late(bIn, 100, 130), lost(bIn, 200, 220)}, map[string]string{kept: "fail"}},
		{"a gap, and ua-a stopped later", []func(map[string]string){silent, late(aOut, 200, 230), late(bIn, 180, 210), late(aIn, 200, 230)}, map[string]string{kept: "fail"}},
		{"ua-b stopped until the end of a gap", []func(map[string]string){late(bOut, 103, 120), late(bIn, 100, 120), late(aIn, 103, 120)}, map[string]string{kept: "void"}},
		{"ua-b stopped when the run ended the call", []func(map[string]string){set("call/until", at(7.9).Format(time.RFC3339Nano)+"\n"), late(bOut, 375, 399), late(bIn, 375, 399), late(aIn, 375, 399)},
			map[string]string{kept: "void"}},
		{"ua-b stopped, and two packets were lost", []func(map[string]string){late(bOut, 100, 120), late(bIn, 100, 120), late(aIn, 100, 120), lost(bIn, 118, 119), lost(bIn, 101, 102)}, map[string]string{kept: "void"}},
		{"ua-b stopped, and all but the first packet was lost", []func(map[string]string){late(bOut, 100, 120), late(bIn, 100, 120), late(aIn, 100, 120), lost(bIn, 101, 120)}, map[string]string{kept: "fail"}},
		{"ua-b stopped, media lost from its stop on", []func(map[string]string){late(bOut, 100, 120), late(bIn, 100, 120), late(aIn, 100, 120), lost(bIn, 117, 133)}, map[string]string{kept: "fail"}},
		{"ua-b stopped, media lost before the request", []func(map[string]string){late(bOut, 100, 120), late(bIn, 100, 120), late(aIn, 100, 120), lost(bIn, 10, 30)}, map[string]string{kept: "void"}},
		{"ua-b stopped, media lost after the run ended the call", []func(map[string]string){set("call/until", at(7.5).Format(time.RFC3339Nano)+"\n"), late(bOut, 100, 120), late(bIn, 100, 120), late(aIn, 100, 120), lost(bIn, 380, 400)},
			map[string]string{kept: "void"}},
		{"media held from ua-a's stop over the request", []func(map[string]string){late(aOut, 40, 55), late(bIn, 40, 75)}, map[string]string{kept: "fail"}},
		{"media held, ua-b stopped as the run ended the call", []func(map[string]string){set("call/until", at(7.5).Format(time.RFC3339Nano)+"\n"), late(bIn, 355, 395), late(bOut, 373, 395), late(aIn, 373, 395)},
			map[string]string{kept: "fail"}},
		{"ua-a ran in batches that were all lost", []func(map[string]string){batches, lost(bIn, 100, 170)}, map[string]string{kept: "fail"}},
		{"ua-a stopped, and all it owed was lost", []func(map[string]string){late(aOut, 100, 120), lost(bIn, 100, 120)}, map[string]string{kept: "fail"}},
		{"ua-a stopped, and more than it owed was lost", []func(map[string]string){late(aOut, 100, 120), lost(bIn, 100, 133)}, map[string]string{kept: "fail"}},
		{"ua-b stopped, and 300 ms were lost", []func(map[string]string){late(bOut, 100, 120), late(bIn, 100, 120), late(aIn, 100, 120), lost(bIn, 102, 117)}, map[string]string{kept: "void"}},
		{"ua-b stopped, and 320 ms were lost", []func(map[string]string){late(bOut, 100, 120), late(bIn, 100, 120), late(aIn, 100, 120), lost(bIn, 102, 118)}, map[string]string{kept: "fail"}},
		{"ua-a stopped twice in one gap", []func(map[string]string){late(aOut, 100, 114), late(aOut, 115, 129), late(bIn, 100, 129), lost(bIn, 100, 115)}, map[string]string{kept: "void"}},
		{"ua-b stopped for the last 160 ms of a gap", []func(map[string]string){late(bIn, 100, 115), late(bOut, 107, 115), late(aIn, 107, 115)}, map[string]string{kept: "void"}},
		{"ua-a stopped between packets that were all lost", []func(map[string]string){late(aOut, 107, 127), lost(bIn, 100, 134)}, map[string]string{kept: "fail"}},
		{"media lost, and one held from before", []func(map[string]string){swapped}, map[string]string{kept: "fail"}},
		{"media held after ua-b ran again", []func(map[string]string){late(bIn, 100, 134), late(bOut, 100, 120), late(aIn, 100, 120)}, map[string]string{kept: "fail"}},
		{"a gap, then a stop of ua-a, ua-b's clock ahead", []func(map[string]string){lost(bIn, 100, 118), late(aOut, 119, 140), late(bIn, 101, 122), late(aIn, 119, 140), ahead(bOut), ahead(bIn)},
			map[string]string{kept: "fail"}},
		{"media held, ua-b ran again before it came", []func(map[string]string){late(bIn, 100, 120), late(bOut, 104, 111), late(aIn, 104, 111)}, map[string]string{kept: "fail"}},
		{"media held 340 ms, ua-b ran again before it came", []func(map[string]string){late(bIn, 100, 116), late(bOut, 104, 107), late(aIn, 104, 107)}, map[string]string{kept: "fail"}},
		{"media held, ua-b read it but sent nothing yet", []func(map[string]string){late(bIn, 100, 120), late(bOut, 100, 130), late(aIn, 100, 130)}, map[string]string{kept: "fail"}},
		{"media held that ua-a sent before it stopped", []func(map[string]string){late(bIn, 100, 120), late(aOut, 104, 111)}, map[string]string{kept: "fail"}},
		{"a stop of ua-a, then a gap", []func(map[string]string){late(aOut, 95, 100), late(bIn, 95, 100), lost(bIn, 101, 119)}, map[string]string{kept: "fail"}},
		{"a stop of ua-a, then a gap, its clock ahead", []func(map[string]string){late(aOut, 95, 100), late(bIn, 95, 100), late(bIn, 101, 119), ahead(aOut), ahead(aIn)},
			map[string]string{kept: "fail"}},
		{"ua-a's log cut, a stop of ua-b", []func(map[string]string){late(bOut, 100, 120), late(bIn, 100, 120), cut("call/" + aIn)}, map[string]string{kept: "void"}},
		{"ua-a's stream began anew", []func(map[string]string){anew, silent}, map[string]string{kept: "fail"}},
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
			dir, files := filepath.Join(t.TempDir(), "dra"), b02Run()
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
				if s := fmt.Sprint(o.Reasons); o.Kind == kept && strings.HasPrefix(tc.name, "ua-") && o.Result == "void" && !strings.Contains(s, "did not run") {
					t.Errorf("%s does not say that a UA did not run: %s", kept, s)
				}
			}
			if len(obs) != 3 || fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("B02 = %+v, want 3 rows and only %v not to hold", obs, tc.want)
			}
		})
	}
}

// stopUA has ua-a of a call stop, so that it sends and reads the packets
// from from up to to at the time of packet to.
func stopUA(call string, from, to int) func(map[string]string) {
	return func(f map[string]string) {
		for _, log := range []string{"/ua-a/out/rtp-out.tsv", "/ua-b/out/rtp-in.tsv", "/ua-a/out/rtp-in.tsv"} {
			l := strings.SplitAfter(f[call+log], "\n")
			at, _, _ := strings.Cut(l[to], "\t")
			for i := from; i < to; i++ {
				_, rest, _ := strings.Cut(l[i], "\t")
				l[i] = at + "\t" + rest
			}
			f[call+log] = strings.Join(l, "")
		}
	}
}

// sentTo has a packet of ua in call go to addr.
func sentTo(call, ua, addr string) func(map[string]string) {
	return func(f map[string]string) {
		log := call + "/" + ua + "/out/rtp-out.tsv"
		l := strings.SplitAfter(f[log], "\n")
		p := strings.Split(l[200], "\t")
		p[2] = addr
		l[200] = strings.Join(p, "\t")
		f[log] = strings.Join(l, "")
	}
}

// The arms with KubeVoIP measure what came of replica 2: an observation
// holds with what KubeVoIP did not do as its reasons, and only missing
// evidence, or a call whose media went elsewhere, voids it.
func TestB02KubeVoIP(t *testing.T) {
	t.Parallel()
	stop := stopUA("call", 200, 220)
	line := func(s float64, object string) string {
		return at(s).Format(time.RFC3339Nano) + ` {"type":"MODIFIED","object":` + object + "}\n"
	}
	kubevoip := func() map[string]string {
		f := b02Run()
		f["plan.json"], f["install.txt"] = `{"arm": "kubevoip-widen"}`, "g2 seed=7 blocks=2 kubevoip\n"
		for _, l := range []string{"call/ua-a/out/rtp-out.tsv", "call/ua-b/out/rtp-out.tsv"} {
			f[l] = strings.ReplaceAll(f[l], ourRelay, "10.77.0.241:22000")
		}
		f["mediarelays-watch.json"] = line(0, `{"metadata":{"name":"relay","uid":"m","resourceVersion":"1"},"spec":{"replicas":2}}`) +
			line(1, `{"metadata":{"name":"relay","uid":"m","resourceVersion":"2"},"spec":{"replicas":3}}`)
		f["deployments-watch.json"] = line(0, `{"metadata":{"name":"relay-rtpengine-1","uid":"d1","resourceVersion":"1"}}`) +
			line(2, `{"metadata":{"name":"relay-rtpengine-2","uid":"d2","resourceVersion":"3"}}`)
		f["endpointslices-watch.json"] = line(3, `{"metadata":{"name":"e2","uid":"e2","resourceVersion":"5"}}`)
		f["pods-watch.json"] = line(3, `{"metadata":{"name":"p2","uid":"p2","resourceVersion":"4","labels":{"app.kubernetes.io/instance":"relay-2"}},`+
			`"status":{"conditions":[{"type":"Ready","status":"True"}]}}`)
		return f
	}
	noReady := func(f map[string]string) {
		f["pods-watch.json"] = strings.ReplaceAll(f["pods-watch.json"], `"True"`, `"False"`)
	}
	silent := func(f map[string]string) {
		l := strings.SplitAfter(f["call/ua-b/out/rtp-in.tsv"], "\n")
		f["call/ua-b/out/rtp-in.tsv"] = strings.Join(append(l[:100:100], l[120:]...), "")
	}
	// probed has 30 probes after replica 2 was Ready, all as probe 3, which
	// went through an old replica, and no other.
	probed := func(f map[string]string) {
		f["probes.tsv"] = ""
		for i := 3; i < 33; i++ {
			f["probes.tsv"] += fmt.Sprintf("%d\t%s\n", i, at(63).Format(time.RFC3339Nano))
			for _, l := range []string{"ua-c/out/rtp-in.tsv", "ua-c/out/rtp-out.tsv", "ua-c/out/exit-status", "ua-d/out/rtp-in.tsv", "ua-d/out/rtp-out.tsv", "ua-d/out/exit-status"} {
				f[fmt.Sprintf("probes/%d/%s", i, l)] = f["probes/3/"+l]
			}
		}
	}
	nonePassed := func(f map[string]string) {
		for _, l := range []string{"ua-c/out/rtp-in.tsv", "ua-c/out/rtp-out.tsv", "ua-d/out/rtp-in.tsv", "ua-d/out/rtp-out.tsv"} {
			f["probes/3/"+l] = ""
		}
		probed(f)
	}
	for _, tc := range []struct {
		name, dir string
		edit      func(map[string]string)
		want      string // each row that has reasons, and its result
		err       bool
	}{
		{"all of it", "kubevoip-widen", func(map[string]string) {}, "", false},
		{"the other arm", "kubevoip-replicas", func(f map[string]string) { f["plan.json"] = `{"arm": "kubevoip-replicas"}` }, "", false},
		{"a gap in the call", "kubevoip-widen", silent, "b02-call-kept holds", false},
		{"a gap in the call, its end not noted", "kubevoip-widen", func(f map[string]string) { silent(f); delete(f, "call/until") }, "b02-call-kept void", false},
		{"no exit status, so logs that may lack lines", "kubevoip-widen", func(f map[string]string) { silent(f); delete(f, "call/ua-a/out/exit-status") }, "b02-call-kept void", false},
		{"a gap in the call, and a stop of ua-a", "kubevoip-widen", func(f map[string]string) { stop(f); silent(f) }, "b02-call-kept holds", false},
		{"a stop of ua-a", "kubevoip-widen", stop, "b02-call-kept void", false},
		{"the call from UA to UA", "kubevoip-widen", sentTo("call", "ua-a", "10.77.0.22:4000"), "b02-call-kept void", false},
		{"the call to another address, at a port of KubeVoIP", "kubevoip-widen", sentTo("call", "ua-a", "10.77.0.22:22000"), "b02-call-kept void", false},
		{"the call below KubeVoIP's ports", "kubevoip-replicas", func(f map[string]string) {
			f["plan.json"] = `{"arm": "kubevoip-replicas"}`
			sentTo("call", "ua-b", "10.77.0.241:21998")(f)
		}, "b02-call-kept void", false},
		{"a gap in the call from UA to UA", "kubevoip-widen", func(f map[string]string) { silent(f); sentTo("call", "ua-a", "10.77.0.22:4000")(f) },
			"b02-call-kept void", false},
		{"no probe through replica 2", "kubevoip-widen", probed, "b02-first-call holds", false},
		{"no probe passed at all", "kubevoip-widen", nonePassed, "b02-first-call void", false},
		{"never Ready", "kubevoip-widen", func(f map[string]string) { noReady(f); f["gave-up"] = at(301).Format(time.RFC3339Nano) + "\n" },
			"b02-added holds b02-first-call holds", false},
		{"not Ready, a wait that broke off", "kubevoip-widen", noReady, "b02-added void b02-first-call void", false},
		{"an empty watch of Deployments", "kubevoip-widen", func(f map[string]string) { f["deployments-watch.json"] = "" }, "b02-added void", false},
		{"no request seen", "kubevoip-widen", func(f map[string]string) { f["mediarelays-watch.json"] = "" },
			"b02-added void b02-first-call void b02-call-kept void", false},
		{"KubeVoIP not installed", "kubevoip-widen", func(f map[string]string) { f["install.txt"] = "g2 seed=7\n" }, "", true},
		{"KubeVoIP in dra", "dra", func(f map[string]string) { f["plan.json"] = `{"arm": "dra"}` }, "", true},
		{"another arm", "kubevoip", func(f map[string]string) { f["plan.json"] = `{"arm": "kubevoip"}` }, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, files := filepath.Join(t.TempDir(), tc.dir), kubevoip()
			tc.edit(files)
			for f, s := range files {
				writeFile(t, filepath.Join(dir, f), s)
			}
			obs, err := B02(dir)
			var got []string
			for _, o := range obs {
				if len(o.Reasons) > 0 {
					got = append(got, o.Kind+" "+string(o.Result))
				}
				if s := fmt.Sprint(o.Reasons); strings.HasPrefix(tc.name, "a gap") && o.Kind == "b02-call-kept" && !strings.Contains(s, "arrived for") {
					t.Errorf("%s does not give the gap: %q", o.Kind, s)
				}
			}
			if strings.Join(got, " ") != tc.want || (err != nil) != tc.err || err == nil && len(obs) != 3 {
				t.Errorf("B02 = %+v, %v; want reasons only for %q, an error %v", obs, err, tc.want, tc.err)
			}
		})
	}
}
