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

package g1

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// g2Record copies testdata/g2record to a new run directory, applies each
// edit to the file it names, and returns the directory and its pods.json.
// A nil edit removes the file.
func g2Record(t *testing.T, edits map[string]func(string) string) (string, []byte) {
	t.Helper()
	dir := t.TempDir()
	rec := filepath.Join("testdata", "g2record")
	// Kamailio's config and Pod were the same at the start.
	if err := errors.Join(os.CopyFS(dir, os.DirFS(rec)), os.CopyFS(filepath.Join(dir, "record", "g2-start"), os.DirFS(filepath.Join(rec, "record", "g2")))); err != nil {
		t.Fatal(err)
	}
	for name, f := range edits {
		name = filepath.Join(dir, name)
		if f == nil {
			if err := os.Remove(name); err != nil {
				t.Fatal(err)
			}
			continue
		}
		b, err := os.ReadFile(name)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o755), os.WriteFile(name, []byte(f(string(b))), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	pods, err := os.ReadFile(filepath.Join(dir, "pods.json"))
	if err != nil {
		t.Fatal(err)
	}
	return dir, pods
}

// labImages is the lab build's record of the Kamailio it pulled, which
// ran in testdata/g2record.
var labImages = []lab.ImageRef{{Name: "kamailio", Kind: "registry",
	Ref:          "ghcr.io/kamailio/kamailio-ci:6.1.6@sha256:232dffbfb979cb74400df0df4c0519470aeb096acb3380388f28627b811084c4",
	ConfigDigest: "sha256:2bf345ca641c467474ec150d7d7d6ee22490220b3c0ba453dce636f6bd58d436",
	RepoDigests:  []string{"ghcr.io/kamailio/kamailio-ci@sha256:232dffbfb979cb74400df0df4c0519470aeb096acb3380388f28627b811084c4"}}}

func replace(old, new string) func(string) string {
	return func(s string) string { return strings.Replace(s, old, new, 1) }
}

// testdata/g2record holds a lab run's record/g2, plus
// kamailio-restarts.txt, which the run predates, and its Kamailio Pod with
// another Pod and a ResourceSlice in pods.json. The SetAuthorities, the
// ControlTerm, the voip-controller Pod and the clock probes, cut to two
// probes each, are of a later run; those of the UAs' VMs are cp's.
// relay-1's log is the first lines of a relay's, and events.json has the
// Events of a Kamailio Pod on kind. kubectl exec cat of the Pod's g2.cfg
// has no final newline, and stage-g2.cfg.sha256 is g2cfg_sha256 of the
// stage's file, which has one.
func TestNoteG2(t *testing.T) {
	const (
		cfg       = "record/g2/kamailio/g2.cfg"
		answers   = "record/g2/kamailio/cfg-get.txt"
		sets      = "record/g2/setauthorities.json"
		term      = "record/g2/controlterms.json"
		probe     = "record/g2/clock/probe-"
		events    = "record/g2/events.json"
		relayLog  = "record/g2/logs/relay-voip-ns1-relay-1.log"
		relayID   = "containerd://4cbc4809552eff3657bd5eca93855e7e56aa4f6c4dad9d92da9cf3e9e80db86f"
		forbidden = "\t\txlog(\"L_WARN\", \"G2-FORBIDDEN src=$proto:$si:$sp ci=$ci\\n\");\n"
		kamailio  = "sha256:232dffbfb979cb74400df0df4c0519470aeb096acb3380388f28627b811084c4"
		config    = "sha256:2bf345ca641c467474ec150d7d7d6ee22490220b3c0ba453dce636f6bd58d436"
		executor  = "sha256:b83f84d822b15003781b43877bff3a472860822f939795c2b4be5ff65a32da41"
		labID     = `"imageID": "ghcr.io/kamailio/kamailio-ci@` + kamailio + `"`
	)
	none := func(string) string { return `{"items": []}` }
	skipped := func(string) string { return "worker-a 10.78.0.11\n" }
	b, err := os.ReadFile(filepath.Join("testdata", "g2record", cfg))
	if err != nil {
		t.Fatal(err)
	}
	older := strings.TrimRight(string(b), "\n") + "\n# older"
	unlogged := func(string) string { return "815903035b24a488322122d6db2a7b950d19965e1475250bfdf16d0d6d6ac991\n" }
	olderSum := func(string) string { return fmt.Sprintf("%x\n", sha256.Sum256([]byte(older))) }
	for _, tc := range []struct {
		name  string
		edits map[string]func(string) string
		want  string
	}{
		{name: "as the lab recorded it"},
		{name: "a Pod copy with final newlines", edits: map[string]func(string) string{cfg: func(s string) string { return s + "\n\n" }}},
		{name: "kind's image ID", edits: map[string]func(string) string{"pods.json": replace(labID, `"imageID": "`+config+`"`)}},
		{name: "a changed line", edits: map[string]func(string) string{cfg: replace(`t_reply("403", "Forbidden")`, `t_reply("403", "Refused")`)},
			want: " at the end, the stage's "},
		{name: "another g2.cfg at the start", edits: map[string]func(string) string{"record/g2-start/kamailio/g2.cfg": replace("use_dns_failover=0", "use_dns_failover=1")},
			want: " at the start, the stage's "},
		{name: "an older chart's g2.cfg at the start", edits: map[string]func(string) string{"record/g2-start/kamailio/g2.cfg": func(string) string { return older },
			"record/g2-start/stage-g2.cfg.sha256": olderSum}},
		{name: "neither chart's g2.cfg at the start", edits: map[string]func(string) string{"record/g2-start/kamailio/g2.cfg": func(string) string { return older + "#" },
			"record/g2-start/stage-g2.cfg.sha256": olderSum},
			want: " at the start, the stage's "},
		{name: "no read at the start", edits: map[string]func(string) string{"record/g2-start/kamailio/g2.cfg": nil}, want: "g2-start/kamailio/g2.cfg: no such file"},
		{name: "refused by kamailio -c", edits: map[string]func(string) string{"record/g2/logs/kamailio-check.log": replace("config file ok", "bad config file")},
			want: "at the end: core.use_dns_failover: logs/kamailio-check.log has no \"config file ok\""},
		{name: "a setting that cfg.get reads was not read", edits: map[string]func(string) string{answers: replace("core.debug\t2 ", "core.debug\terror: connection refused")},
			want: `cfg.get core.debug at the end answered "error: connection refused"`},
		{name: "no settings read at the start", edits: map[string]func(string) string{"record/g2-start/kamailio/cfg-get.txt": nil}, want: "g2-start/kamailio/cfg-get.txt: no such file"},
		// A stage from before g2.cfg logged its 403 replies.
		{name: "no G2-FORBIDDEN line", edits: map[string]func(string) string{cfg: replace(forbidden, ""), "record/g2-start/kamailio/g2.cfg": replace(forbidden, ""),
			"record/g2/stage-g2.cfg.sha256": unlogged, "record/g2-start/stage-g2.cfg.sha256": unlogged},
			want: "the Kamailio Pod's g2.cfg logs no G2-FORBIDDEN line"},
		{name: "no Kamailio Pod", edits: map[string]func(string) string{"pods.json": replace(`"app.kubernetes.io/name": "kamailio"`, `"app.kubernetes.io/name": "other"`)},
			want: "the snapshot has 0 Kamailio Pods, want 1"},
		{name: "two Kamailio Pods", edits: map[string]func(string) string{"pods.json": replace(`"name": "relay-1",`,
			`"name": "relay-1", "labels": {"app.kubernetes.io/name": "kamailio", "app.kubernetes.io/part-of": "dra-voip"},`)},
			want: "the snapshot has 2 Kamailio Pods, want 1"},
		{name: "KubeVoIP's Kamailio Pod too", edits: map[string]func(string) string{"pods.json": replace(`"items": [`, `"items": [{"kind": "Pod", "metadata": {
			"name": "home-sip-gateway", "namespace": "kubevoip", "labels": {"app.kubernetes.io/name": "kamailio", "app.kubernetes.io/part-of": "kubevoip"}}},`)}},
		{name: "another Kamailio image", edits: map[string]func(string) string{"pods.json": replace(`"image": "ghcr.io/kamailio/kamailio-ci:6.1.6@`,
			`"image": "ghcr.io/kamailio/kamailio-ci:6.1.7@`)},
			want: "the build has no record of Kamailio's image ghcr.io/kamailio/kamailio-ci:6.1.7@" + kamailio},
		{name: "an image ID the record does not name", edits: map[string]func(string) string{"pods.json": replace(labID, `"imageID": "ghcr.io/kamailio/kamailio-ci@`+executor+`"`)},
			want: `ran Kamailio's image "ghcr.io/kamailio/kamailio-ci@` + executor + `", which the build's record`},
		{name: "no Kamailio image ID", edits: map[string]func(string) string{"pods.json": replace(labID, `"imageID": ""`)},
			want: `ran Kamailio's image "", which the build's record`},
		{name: "no executor image ID", edits: map[string]func(string) string{"pods.json": replace(`"imageID": "localhost/dra-voip/voip-kamailio-executor@`+executor+`"`, `"imageID": ""`)},
			want: "has no image ID of container executor"},
		{name: "no UA list", edits: map[string]func(string) string{"record/g2/kamailio/ua.list": nil}, want: "ua.list: no such file"},
		{name: "no SetAuthorities read", edits: map[string]func(string) string{sets: nil}, want: "setauthorities.json: no such file"},
		{name: "a required field left empty", edits: map[string]func(string) string{sets: nil}, want: "kamailio.setsSHA256: is required"},
		{name: "a required field of g2 left empty", edits: map[string]func(string) string{term: nil}, want: "g2.controlTerm: is required"},
		{name: "no SetAuthority", edits: map[string]func(string) string{sets: none}, want: "setauthorities.json: want one or more objects, all of kind SetAuthority"},
		// As g2_record leaves it when kubectl fails.
		{name: "an empty ControlTerm file", edits: map[string]func(string) string{term: func(string) string { return "" }}, want: "controlterms.json: unexpected end of JSON input"},
		{name: "no ControlTerm", edits: map[string]func(string) string{term: none}, want: "controlterms.json: want one or more objects, all of kind ControlTerm"},
		{name: "another kind", edits: map[string]func(string) string{term: replace(`"kind": "ControlTerm"`, `"kind": "RelayEpoch"`)},
			want: "controlterms.json: want one or more objects, all of kind ControlTerm"},
		{name: "witness source none", edits: map[string]func(string) string{"pods.json": replace("--witness-source=kamailio", "--witness-source=none")},
			want: `the voip-controller Pods have --witness-source ["none"], want kamailio`},
		{name: "no voip-controller Pod", edits: map[string]func(string) string{"pods.json": replace(`"app.kubernetes.io/name": "voip-controller"`, `"app.kubernetes.io/name": "other"`)},
			want: "the voip-controller Pods have --witness-source [], want kamailio"},
		{name: "no probe of a UA's VM", edits: map[string]func(string) string{probe + "ua-2.txt": nil}, want: "the clock probe of ua-2: open "},
		{name: "a probe with no final line", edits: map[string]func(string) string{probe + "cp.txt": func(s string) string { return s[:strings.Index(s, "final")] }},
			want: "the clock probe of cp: no probe or no final line"},
		{name: "a worker whose VM did not answer", edits: map[string]func(string) string{probe + "worker-b.txt": nil,
			"record/skipped.txt": func(string) string { return "worker-b 10.78.0.12\n" }}},
		{name: "no Events", edits: map[string]func(string) string{events: nil}, want: "events.json: open "},
		{name: "no Event of the executor", edits: map[string]func(string) string{events: replace(`"component": "voip-kamailio-executor"`, `"component": "kubelet"`)},
			want: "events.json has no Event of the executor"},
		{name: "no log of a relay", edits: map[string]func(string) string{relayLog: nil}, want: "relay-voip-ns1-relay-1.log: no such file"},
		{name: "a relay whose VM did not answer", edits: map[string]func(string) string{relayLog: nil, probe + "worker-a.txt": nil, "record/skipped.txt": skipped}},
		// As in a case that places no call.
		{name: "a relay whose container never ran", edits: map[string]func(string) string{relayLog: nil,
			"pods.json": replace(relayID, "")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, pods := g2Record(t, tc.edits)
			var r VariantRun
			err := r.NoteG2(dir, pods, labImages)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("NoteG2() = %v, want %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatalf("NoteG2() = %v, want nil", err)
			}
			want := runjson.Kamailio{Image: config, CfgSHA256: "9b5568195d26ec9a3d98c17df123adbe97668981a671fec77e5f10935be0372b",
				SetsSHA256: "f7c214123c066fe6f0e181964a107dff5bd8bdb230d2e9b07c7be91090fea012"}
			if k := r.Kamailio; k == nil || k.Image != want.Image || k.CfgSHA256 != want.CfgSHA256 || k.SetsSHA256 != want.SetsSHA256 {
				t.Errorf("kamailio = %+v, want %+v", k, want)
			}
			var got []string
			for _, c := range r.Kamailio.CfgReads {
				got = append(got, fmt.Sprintf("%s %s.%s=%s", c.At, c.Group, c.Name, c.Value))
			}
			if want := []string{"start core.use_dns_failover=0", "start tm.cancel_b_method=1", "end core.use_dns_failover=0", "end tm.cancel_b_method=1"}; !slices.Equal(got, want) {
				t.Errorf("cfgReads = %q, want %q", got, want)
			}
			if m := r.Kamailio.Modparams; m["rtpengine.ping_interval"] != "0" || m["rtpengine.ping_mode"] != "0" {
				t.Errorf("modparams = %v, want no pings", m)
			}
			wantG2 := runjson.G2{WitnessSource: "kamailio", UAListSHA256: "55510ba27f17c792016ef17727a5401bddaf5a9a2dee5911e01796fa3a1bf78a",
				ExecutorImage: runjson.PodImage{Ref: "localhost/dra-voip/voip-kamailio-executor@" + executor, Digest: executor}}
			if g := r.G2; g == nil || g.WitnessSource != wantG2.WitnessSource || g.UAListSHA256 != wantG2.UAListSHA256 || g.ExecutorImage != wantG2.ExecutorImage {
				t.Errorf("g2 = %+v, want %+v", g, wantG2)
			}
			var reads []runjson.CfgRead
			b, err := os.ReadFile(filepath.Join(dir, "record", "g2", "cfg-reads.json"))
			if err := errors.Join(err, json.Unmarshal(b, &reads)); err != nil {
				t.Fatal(err)
			}
			for _, want := range []runjson.CfgRead{{At: "start", Group: "core", Name: "debug", Value: "2", Source: "rpc"},
				{At: "end", Group: "tm", Name: "wt_timer", Value: "32000", Source: "config", Reason: "cfg.get: error: 400 - Variable exists, but it is not readable via RPC interface"}} {
				if !slices.Contains(reads, want) {
					t.Errorf("cfg-reads.json %+v lacks %+v", reads, want)
				}
			}
			for id, path := range map[runjson.ID]runjson.RelPath{r.G2.SetAuthority: sets, r.G2.ControlTerm: term, "g2-events": events} {
				if !slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.ID == id && f.Path == path && f.Kind == "api-snapshot" }) {
					t.Errorf("files %+v, want %s as %q", r.Files, path, id)
				}
			}
			_, removed := tc.edits[relayLog]
			if listed := slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.Path == relayLog }); listed == removed {
				t.Errorf("run.json lists relay-1's log: %t", listed)
			}
		})
	}
}

// TestNoteRawG2 has the record in raw, where run.json lists its files, also
// when one of them is missing.
func TestNoteRawG2(t *testing.T) {
	for name, edits := range map[string]map[string]func(string) string{"whole": nil, "no Events": {"record/g2/events.json": nil}} {
		src, pods := g2Record(t, edits)
		dir := t.TempDir()
		if err := os.CopyFS(filepath.Join(dir, "raw"), os.DirFS(src)); err != nil {
			t.Fatal(err)
		}
		r := VariantRun{}
		if err := r.Save(dir, "plan", "harness-log", "plan.txt", []byte("p")); err != nil {
			t.Fatal(err)
		}
		if err := r.noteRawG2(dir, pods, labImages); (err == nil) != (edits == nil) {
			t.Errorf("%s: noteRawG2() = %v", name, err)
		}
		if errs := g0a.CheckFiles(dir, r.Files); len(errs) > 0 || len(r.Files) < 5 {
			t.Errorf("%s: %d files listed, wrong are %v", name, len(r.Files), errs)
		}
	}
}

// A read of the cluster that failed hides no 403 reply in Kamailio's log.
func TestNoteG2CountsWithoutObjects(t *testing.T) {
	empty := func(string) string { return "" }
	for _, tc := range []struct {
		file, want string
		edit       func(string) string
	}{
		{"record/g2/setauthorities.json", "setauthorities.json: unexpected end of JSON input", empty},
		{"record/g2/controlterms.json", "controlterms.json: unexpected end of JSON input", empty},
		{"pods.json", `--witness-source ["none"]`, replace("--witness-source=kamailio", "--witness-source=none")},
	} {
		t.Run(tc.file, func(t *testing.T) {
			dir, pods := g2Record(t, map[string]func(string) string{tc.file: tc.edit,
				"record/g2/logs/kamailio.log": func(s string) string {
					return s + " 9(16) WARNING: <script>: G2-FORBIDDEN src=udp:10.77.0.23:5060 ci=c3\n"
				}})
			var r VariantRun
			if err := r.NoteG2(dir, pods, labImages); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("NoteG2() = %v, want %q", err, tc.want)
			}
			if r.G2 == nil || r.G2.Replies403 == nil || *r.G2.Replies403 != 1 {
				t.Errorf("g2 = %+v, want one 403 reply", r.G2)
			}
		})
	}
}

// With another g2.cfg than the stage's, a line in Kamailio's log still
// counts. That g2.cfg may not log them all, so counts of 0 are left out.
func TestNoteG2CountsOtherCfg(t *testing.T) {
	for _, tc := range []struct {
		name, log       string
		shared, replies int64
	}{
		{name: "no line"},
		{"a guard line", " 9(16) WARNING: <script>: G2-SHARED-ADDRESS ea=10.77.0.12 ci=c1\n", 1, 0},
		{"a 403 reply", " 9(16) WARNING: <script>: G2-FORBIDDEN src=udp:10.77.0.23:5060 ci=c3\n", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, pods := g2Record(t, map[string]func(string) string{
				"record/g2/kamailio/g2.cfg":   replace("use_dns_failover=0", "use_dns_failover=1"),
				"record/g2/logs/kamailio.log": func(s string) string { return s + tc.log }})
			var r VariantRun
			if err := r.NoteG2(dir, pods, labImages); err == nil || !strings.Contains(err.Error(), " at the end, the stage's ") {
				t.Errorf("NoteG2() = %v, want an error for g2.cfg", err)
			}
			if tc.log == "" {
				if r.G2 != nil {
					t.Errorf("g2 = %+v, want none", r.G2)
				}
				return
			}
			if r.G2 == nil || r.G2.GuardLines["G2-SHARED-ADDRESS"] != tc.shared || r.G2.Replies403 == nil || *r.G2.Replies403 != tc.replies {
				t.Errorf("g2 = %+v, want %d G2-SHARED-ADDRESS lines and %d 403 replies", r.G2, tc.shared, tc.replies)
			}
		})
	}
}

// Without a config digest a build record matches no Pod, neither by a
// repo digest nor by an empty image ID.
func TestNoteG2NoConfigDigest(t *testing.T) {
	im := labImages[0]
	im.ConfigDigest = ""
	for _, id := range []string{im.RepoDigests[0], ""} {
		dir, pods := g2Record(t, map[string]func(string) string{"pods.json": replace(`"imageID": "`+im.RepoDigests[0]+`"`, `"imageID": "`+id+`"`)})
		var r VariantRun
		if err := r.NoteG2(dir, pods, []lab.ImageRef{im}); err == nil || !strings.Contains(err.Error(), "with a config digest") {
			t.Errorf("image ID %q: NoteG2() = %v, want an error for the config digest", id, err)
		}
	}
}

// The lab's Kamailio log has G2-READY and no guard or 403 line. The
// restart counts that g2_record read before and after the logs, not
// those in pods.json, which g3.sh record writes earlier, say which logs
// there are.
func TestNoteG2GuardLines(t *testing.T) {
	const (
		log      = "record/g2/logs/kamailio.log"
		previous = "record/g2/logs/kamailio-previous.log"
		counts   = "record/g2/logs/kamailio-restarts.txt"
		uid      = "d625b2ff-bbae-46b9-8714-21c68ff9ef8c" // the Pod in pods.json
		first    = uid + " 0 c1 -"
		second   = uid + " 1 c2 c1"
		ready    = " 1(8) NOTICE: <script>: G2-READY\n"
		reply403 = " 9(16) WARNING: <script>: G2-FORBIDDEN src=udp:10.77.0.23:5060 ci=c3\n"
		unread   = `failed to open log file "/var/log/pods/kamailio/1.log": no such file or directory`
	)
	restarts := func(before, after string) func(string) string {
		return func(string) string { return before + "\n" + after + "\n" }
	}
	podsRestarted := func(s string) string {
		i := strings.Index(s, "\"name\": \"kamailio\",\n            \"ready\"")
		return s[:i] + strings.Replace(s[i:], "\"restartCount\": 0", "\"restartCount\": 1", 1)
	}
	appendLine := func(l string) func(string) string { return func(s string) string { return s + l } }
	is := func(l string) func(string) string { return func(string) string { return l } }
	shared := " 9(16) WARNING: <script>: G2-SHARED-ADDRESS ea=10.77.0.12 ci=c1\n"
	// upgraded is a run whose driver replaced the Pod of the install, u0, by u1
	// and that by the Pod in pods.json, with edits.
	upgraded := func(edits map[string]func(string) string) map[string]func(string) string {
		run := map[string]func(string) string{"record/g2-start/logs/kamailio-restarts.txt": is("u0 0 c0 -\n"),
			"kamailio-pods.txt": is("u0 u1 whole\nu1 " + uid + " whole\n"), "kamailio-pods/u0.log": is(ready), "kamailio-pods/u1.log": is(ready + shared)}
		maps.Copy(run, edits)
		// These files are not in the testdata: a nil edit leaves one out.
		maps.DeleteFunc(run, func(_ string, f func(string) string) bool { return f == nil })
		return run
	}
	for _, tc := range []struct {
		name  string
		edits map[string]func(string) string
		lines []int64 // G2Guards' counts, then the 403 replies; nil when absent
	}{
		{name: "the lab's log", lines: []int64{0, 0, 0, 0}},
		{name: "a guard line and a 403", edits: map[string]func(string) string{log: appendLine(shared + reply403)},
			lines: []int64{0, 1, 0, 1}},
		{name: "a restart", edits: map[string]func(string) string{counts: restarts(second, second),
			log: appendLine(shared + reply403), previous: appendLine(ready + shared + reply403)},
			lines: []int64{0, 2, 0, 2}},
		{name: "a restart before pods.json too", edits: map[string]func(string) string{"pods.json": podsRestarted, counts: restarts(second, second),
			previous: appendLine(ready + shared)}, lines: []int64{0, 1, 0, 0}},
		{name: "a restart in pods.json only", edits: map[string]func(string) string{"pods.json": podsRestarted, previous: appendLine(ready + shared)}},
		// The first count in pods.json is the executor's.
		{name: "a restart of the executor", edits: map[string]func(string) string{"pods.json": replace(`"restartCount": 0`, `"restartCount": 1`)}, lines: []int64{0, 0, 0, 0}},
		{name: "a restart without the log before", edits: map[string]func(string) string{counts: restarts(second, second)}},
		{name: "two restarts", edits: map[string]func(string) string{counts: restarts(uid+" 2 c3 c2", uid+" 2 c3 c2"), previous: appendLine(ready)}},
		{name: "a restart during the logs", edits: map[string]func(string) string{counts: restarts(first, second)}},
		{name: "both logs from a container that waits to restart", edits: map[string]func(string) string{counts: restarts(uid+" 1 c2 c2", uid+" 1 c2 c2"),
			previous: appendLine(ready)}},
		{name: "a container that ended during the logs", edits: map[string]func(string) string{counts: restarts(second, uid+" 1 c2 c2"),
			previous: appendLine(ready)}},
		{name: "a new Pod during the logs", edits: map[string]func(string) string{counts: restarts(first, "u2 0 c1 -")}},
		{name: "a new Pod before the logs", edits: map[string]func(string) string{counts: restarts("u2 0 c1 -", "u2 0 c1 -")}},
		{name: "a new Pod after the install", edits: map[string]func(string) string{"record/g2-start/logs/kamailio-restarts.txt": func(string) string { return "u0 0 c0 -\n" }}},
		{name: "no Pod read at the install", edits: map[string]func(string) string{"record/g2-start/logs/kamailio-restarts.txt": nil}},
		// As g2_record writes when neither read finds one Pod's status.
		{name: "no restart count read", edits: map[string]func(string) string{counts: restarts("", "")}},
		{name: "no count after the logs", edits: map[string]func(string) string{counts: restarts(first, "")}},
		{name: "a count that is no number", edits: map[string]func(string) string{counts: restarts(uid+" null c1 -", uid+" null c1 -")}},
		{name: "no container IDs", edits: map[string]func(string) string{counts: restarts(uid+" 0", uid+" 0")}},
		{name: "no restart counts", edits: map[string]func(string) string{counts: nil}},
		{name: "a negative restart count", edits: map[string]func(string) string{counts: restarts(uid+" -1 c1 -", uid+" -1 c1 -")}},
		// As g2_record keeps when kubectl logs fails.
		{name: "no G2-READY", edits: map[string]func(string) string{log: replace("G2-READY", "")}},
		{name: "a 403 and no G2-READY", edits: map[string]func(string) string{log: func(string) string { return reply403 }}, lines: []int64{0, 0, 0, 1}},
		// As kubectl logs prints it, and exits 0.
		{name: "kubelet's error after G2-READY", edits: map[string]func(string) string{log: appendLine(unread)}},
		{name: "a log that ends inside a line", edits: map[string]func(string) string{log: appendLine(" 9(16) WARNING: <scr")}},
		{name: "a guard line before kubelet's error", edits: map[string]func(string) string{log: appendLine(shared + unread)},
			lines: []int64{0, 1, 0, 0}},
		{name: "a 403 beside a log before the restart that was not read", edits: map[string]func(string) string{counts: restarts(second, second),
			log: appendLine(reply403), previous: appendLine(unread)}, lines: []int64{0, 0, 0, 1}},
		{name: "a log before the restart that was not read whole", edits: map[string]func(string) string{counts: restarts(second, second),
			previous: appendLine(ready + unread)}},
		{name: "no log", edits: map[string]func(string) string{log: nil}},
		// Logs that cannot show that there was none.
		{name: "a 403 after two restarts", edits: map[string]func(string) string{counts: restarts(uid+" 2 c3 c2", uid+" 2 c3 c2"),
			log: appendLine(reply403), previous: appendLine(ready)}, lines: []int64{0, 0, 0, 1}},
		{name: "a guard line before the second restart", edits: map[string]func(string) string{counts: restarts(uid+" 2 c3 c2", uid+" 2 c3 c2"),
			previous: appendLine(ready + shared)}, lines: []int64{0, 1, 0, 0}},
		{name: "a 403 after a restart without the log before", edits: map[string]func(string) string{counts: restarts(second, second),
			log: appendLine(reply403)}, lines: []int64{0, 0, 0, 1}},
		{name: "a 403 and a restart during the logs", edits: map[string]func(string) string{counts: restarts(first, second),
			log: appendLine(reply403)}, lines: []int64{0, 0, 0, 1}},
		{name: "a 403 in both logs of one container", edits: map[string]func(string) string{counts: restarts(uid+" 1 c2 c2", uid+" 1 c2 c2"),
			log: appendLine(reply403), previous: appendLine(ready + reply403)}, lines: []int64{0, 0, 0, 1}},
		{name: "a 403 and a new Pod during the logs", edits: map[string]func(string) string{counts: restarts(first, "u2 0 c1 -"), log: appendLine(reply403)}},
		{name: "a guard line and a new Pod after the install", edits: map[string]func(string) string{log: appendLine(shared),
			"record/g2-start/logs/kamailio-restarts.txt": func(string) string { return "u0 0 c0 -\n" }}, lines: []int64{0, 1, 0, 0}},
		{name: "a 403 and no Pod read at the install", edits: map[string]func(string) string{log: appendLine(reply403),
			"record/g2-start/logs/kamailio-restarts.txt": nil}, lines: []int64{0, 0, 0, 1}},
		{name: "Pods that the driver replaced", edits: upgraded(nil), lines: []int64{0, 1, 0, 0}},
		{name: "a 403 in each Pod", edits: upgraded(map[string]func(string) string{log: appendLine(reply403), "kamailio-pods/u0.log": is(ready + reply403)}),
			lines: []int64{0, 1, 0, 2}},
		{name: "a replaced Pod's log cut", edits: upgraded(map[string]func(string) string{"kamailio-pods.txt": is("u0 u1 cut\nu1 " + uid + " whole\n"),
			"kamailio-pods/u1.log": is(ready)})},
		{name: "a guard line and a replaced Pod's log cut", edits: upgraded(map[string]func(string) string{"kamailio-pods.txt": is("u0 u1 cut\nu1 " + uid + " whole\n")}),
			lines: []int64{0, 1, 0, 0}},
		{name: "a Pod between that has no log", edits: upgraded(map[string]func(string) string{"kamailio-pods.txt": is("u0 u1 whole\nu2 " + uid + " whole\n"),
			"kamailio-pods/u1.log": nil, "kamailio-pods/u2.log": is(ready)})},
		{name: "a replaced Pod without its log", edits: upgraded(map[string]func(string) string{"kamailio-pods/u1.log": nil})},
		{name: "a new Pod after the last one that the driver saw", edits: upgraded(map[string]func(string) string{"kamailio-pods.txt": is("u0 u1 whole\n"),
			"kamailio-pods/u1.log": is(ready)})},
		{name: "a line of the Pods cut", edits: upgraded(map[string]func(string) string{"kamailio-pods.txt": is("u0 u1 whole\nu1 "), "kamailio-pods/u1.log": is(ready)})},
		{name: "a guard line of a replaced Pod and none read of the last", edits: upgraded(map[string]func(string) string{counts: restarts("", "")}),
			lines: []int64{0, 1, 0, 0}},
		{name: "a 403 in a Pod that no line names", edits: upgraded(map[string]func(string) string{"kamailio-pods.txt": nil,
			"kamailio-pods/u0.log": is(ready + reply403), "kamailio-pods/u1.log": nil}), lines: []int64{0, 0, 0, 1}},
		{name: "a 403 in a Pod after a cut line", edits: upgraded(map[string]func(string) string{"kamailio-pods.txt": is("u0 u1 whole\nu1"),
			"kamailio-pods/u1.log": is(ready + reply403)}), lines: []int64{0, 0, 0, 1}},
		{name: "a Pod that no line names", edits: map[string]func(string) string{"kamailio-pods/u0.log": is(ready)}},
		{name: "the last Pod's own log", edits: map[string]func(string) string{"kamailio-pods/" + uid + ".log": is(ready + reply403), log: appendLine(reply403)},
			lines: []int64{0, 0, 0, 1}},
		{name: "a 403 of a new Pod", edits: map[string]func(string) string{counts: restarts("u2 0 c1 -", "u2 0 c1 -"), log: appendLine(reply403)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, pods := g2Record(t, tc.edits)
			var r VariantRun
			if err := r.NoteG2(dir, pods, labImages); err != nil {
				t.Fatalf("NoteG2() = %v, want nil", err)
			}
			var got []int64
			if g := r.G2; g.GuardLines != nil || g.Replies403 != nil {
				for _, k := range runjson.G2Guards {
					got = append(got, g.GuardLines[k])
				}
				if g.Replies403 != nil {
					got = append(got, *g.Replies403)
				}
				if len(g.GuardLines) != len(runjson.G2Guards) {
					t.Errorf("guardLines %v, want only %v", g.GuardLines, runjson.G2Guards)
				}
			}
			if !slices.Equal(got, tc.lines) {
				t.Errorf("guard lines and 403 replies %v, want %v", got, tc.lines)
			}
		})
	}
}
