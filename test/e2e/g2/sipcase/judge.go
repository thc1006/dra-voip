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
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// playSeconds is the length of sipua's play file.
const playSeconds = 1800

// judge is the judge subcommand of the package comment.
func judge(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("judge", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sha := fs.String("oracle", "", "")
	env := fs.String("env", "", "")
	if fs.Parse(args) != nil || fs.NArg() != 2 || *sha == "" || *env == "" || fs.Arg(0) != "m13" && fs.Arg(0) != "ng13" {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	r, err := readRun(fs.Arg(1), *sha, *env)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "sipcase: judge: %v\n", err)
		return 1
	}
	if fs.Arg(0) == "ng13" {
		obs, notes := sip.NG13(r)
		return report(stdout, obs, notes)
	}
	queries, err := answered(fs.Arg(1))
	if err != nil {
		r.Voids = append(r.Voids, err.Error())
	}
	obs, notes := sip.M13(r, queries)
	return report(stdout, obs, notes)
}

// readRun reads the run that sipcase kind and its driver left in dir,
// with the batch of environment env of the approved oracle sha. The
// Run's Unread names a bridge capture it cannot read. Another file that
// is missing or empty voids the run, and one that does not parse is an
// error.
func readRun(dir, sha, env string) (sip.Run, error) {
	p, err := oracle.LoadByHash(sha)
	if err != nil {
		return sip.Run{}, err
	}
	r := sip.Run{Params: p, Journals: map[string][]journal.Record{}, Unread: map[string]string{}}
	if r.Batch, err = p.Batch(env); err != nil {
		return sip.Run{}, err
	}
	if r.Voids = missing(dir); len(r.Voids) > 0 {
		return r, nil
	}
	var epochs v1alpha1.RelayEpochList
	var bqs v1alpha1.BlockQuarantineList
	var errs []error
	for name, v := range map[string]any{"topology.json": &r.Topology, "relayepochs.json": &epochs, "blockquarantines.json": &bqs} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			err = json.Unmarshal(b, v)
		}
		errs = append(errs, err)
	}
	r.Epochs, r.Quarantines = epochs.Items, bqs.Items
	r.Unread["capture/bridge.pcap"] = unread(dir, "capture/bridge.pcap", func(path string) (err error) {
		r.Bridge, r.BridgeStats, err = capture.ReadUDP(path)
		return err
	})
	r.Unread["capture/bridge.stderr"] = unread(dir, "capture/bridge.stderr", func(path string) error {
		b, err := os.ReadFile(path)
		r.BridgeStderr = string(b)
		return err
	})
	for _, relay := range r.Topology.Relays {
		path := filepath.Join(dir, "journals", relay.Name+".journal")
		// A relay that took no call may have no journal.
		if !kept(path) {
			continue
		}
		rs, err := journal.Records(path)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s's journal: %w", relay.Name, err))
		}
		r.Journals[relay.Name] = rs
	}
	var aerr, berr error
	r.A, aerr = readUA(dir, "ua-a", r.Topology)
	r.B, berr = readUA(dir, "ua-b", r.Topology)
	return r, errors.Join(append(errs, aerr, berr)...)
}

// kept reports whether the file at path has anything in it.
func kept(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Size() > 0
}

// unread returns why file name of dir cannot be read: it is missing or
// empty, or read fails on it; else "".
func unread(dir, name string, read func(path string) error) string {
	path := filepath.Join(dir, name)
	if !kept(path) {
		return "missing or empty"
	}
	if err := read(path); err != nil {
		return g0a.MaskText(dir, err.Error())
	}
	return ""
}

// missing returns why the run in dir is void: each file that every run
// needs and that dir lacks or has empty.
func missing(dir string) []string {
	names := []string{"topology.json", "relayepochs.json", "blockquarantines.json"}
	// A UA that sent or got no RTP has an empty rtp-out.tsv or rtp-in.tsv.
	for _, ua := range []string{"ua-a", "ua-b"} {
		for _, f := range []string{"exit-status", "sip.log", "recv.wav"} {
			names = append(names, ua+"/out/"+f)
		}
	}
	var voids []string
	for _, name := range names {
		if !kept(filepath.Join(dir, name)) {
			voids = append(voids, name+" missing or empty")
		}
	}
	return voids
}

// readUA reads what UA name of t wrote into dir's name/out.
func readUA(dir, name string, t topology.Topology) (sip.UA, error) {
	u, err := t.UA(name)
	if err != nil {
		return sip.UA{}, err
	}
	out := filepath.Join(dir, name, "out")
	ua := sip.UA{Name: name, Play: playfile.Spec{UA: name, Freq: tone.Frequencies[u.Tone], Amplitude: g0a.ToneAmplitude, Seconds: playSeconds}}
	var errs [5]error
	exit, err := os.ReadFile(filepath.Join(out, "exit-status"))
	ua.Exit, errs[0] = strings.TrimSpace(string(exit)), err
	ua.SIP, errs[1] = sip.ReadSIPLog(filepath.Join(out, "sip.log"))
	ua.Out, errs[2] = sip.ReadPackets(filepath.Join(out, "rtp-out.tsv"))
	ua.In, errs[3] = sip.ReadPackets(filepath.Join(out, "rtp-in.tsv"))
	_, ua.WAV, errs[4] = wav.Read(filepath.Join(out, "recv.wav"))
	return ua, errors.Join(errs[:]...)
}

// answered returns the queries of dir's queries/queries.jsonl that a
// relay answered, or an error when a line of it is broken.
func answered(dir string) ([]sip.Query, error) {
	b, err := os.ReadFile(filepath.Join(dir, "queries", "queries.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var qs []sip.Query
	n := 0
	for line := range strings.Lines(string(b)) {
		n++
		var rec queryRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return nil, fmt.Errorf("queries/queries.jsonl line %d: %w", n, err)
		}
		if rec.Refused == "" && rec.Error == "" && len(rec.Reply) > 0 {
			qs = append(qs, sip.Query{Relay: rec.Relay, CallID: rec.CallID, Reply: rec.Reply})
		}
	}
	return qs, nil
}

// report prints each observation, its reasons and the notes, and returns
// 0 if every observation holds, 1 if not.
func report(w io.Writer, obs []g1.Observation, notes []string) int {
	code := 0
	for _, o := range obs {
		_, _ = fmt.Fprintf(w, "%s: %s\n", o.Kind, o.Result)
		for _, why := range o.Reasons {
			_, _ = fmt.Fprintf(w, "\t%s\n", why)
		}
		if o.Result != "holds" {
			code = 1
		}
	}
	for _, n := range notes {
		_, _ = fmt.Fprintf(w, "note: %s\n", n)
	}
	return code
}
