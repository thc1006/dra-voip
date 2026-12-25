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
	"cmp"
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
		r.Unread["queries/queries.jsonl"] = g0a.MaskText(fs.Arg(1), err.Error())
	}
	obs, notes := sip.M13(r, queries)
	return report(stdout, obs, notes)
}

// readRun reads the run that sipcase kind and its driver left in dir,
// with the batch of environment env of the approved oracle sha. The
// Run's Unread names each file that it cannot read.
func readRun(dir, sha, env string) (sip.Run, error) {
	p, err := oracle.LoadByHash(sha)
	if err != nil {
		return sip.Run{}, err
	}
	r := sip.Run{Params: p, Journals: map[string][]journal.Record{}, Unread: map[string]string{}}
	if r.Batch, err = p.Batch(env); err != nil {
		return sip.Run{}, err
	}
	read := func(name string, f func(path string) error) {
		path := filepath.Join(dir, name)
		if !kept(path) {
			r.Unread[name] = "missing or empty"
		} else if err := f(path); err != nil {
			r.Unread[name] = g0a.MaskText(dir, err.Error())
		}
	}
	parse := func(v any) func(string) error {
		return func(path string) error {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return json.Unmarshal(b, v)
		}
	}
	read("topology.json", func(path string) error {
		err := parse(&r.Topology)(path)
		_, aerr := r.Topology.UA("ua-a")
		_, berr := r.Topology.UA("ua-b")
		return cmp.Or(err, aerr, berr)
	})
	var epochs v1alpha1.RelayEpochList
	var bqs v1alpha1.BlockQuarantineList
	read("relayepochs.json", parse(&epochs))
	read("blockquarantines.json", parse(&bqs))
	r.Epochs, r.Quarantines = epochs.Items, bqs.Items
	read("capture/bridge.pcap", func(path string) (err error) {
		r.Bridge, r.BridgeStats, err = capture.ReadUDP(path)
		return err
	})
	read("capture/bridge.stderr", func(path string) error {
		b, err := os.ReadFile(path)
		r.BridgeStderr = string(b)
		return err
	})
	// Only the kind driver captures on the relay's own interface.
	if kept(filepath.Join(dir, "capture/relay.pcap")) {
		read("capture/relay.pcap", func(path string) (err error) {
			r.OnRelay, _, err = capture.ReadUDP(path)
			return err
		})
	}
	for _, relay := range r.Topology.Relays {
		name := "journals/" + relay.Name + ".journal"
		// A relay that took no call may have no journal.
		if !kept(filepath.Join(dir, name)) {
			continue
		}
		read(name, func(path string) error {
			// The relay allocates all of its journal at the start.
			if st, err := os.Stat(path); err != nil || st.Size() < journal.Size {
				return cmp.Or(err, errors.New("cut short"))
			}
			rs, err := journal.Records(path)
			if err == nil {
				r.Journals[relay.Name] = rs
			}
			return err
		})
	}
	for name, ua := range map[string]*sip.UA{"ua-a": &r.A, "ua-b": &r.B} {
		u, _ := r.Topology.UA(name)
		*ua = sip.UA{Name: name, Play: playfile.Spec{UA: name, Freq: tone.Frequencies[u.Tone], Amplitude: g0a.ToneAmplitude, Seconds: playSeconds}}
		out := name + "/out/"
		read(out+"exit-status", func(path string) error {
			b, err := os.ReadFile(path)
			ua.Exit = strings.TrimSpace(string(b))
			return err
		})
		read(out+"sip.log", func(path string) (err error) {
			ua.SIP, err = sip.ReadSIPLog(path)
			return err
		})
		read(out+"recv.wav", func(path string) (err error) {
			_, ua.WAV, err = wav.Read(path)
			return err
		})
		// A UA that sent or got no RTP has an empty rtp-out.tsv or rtp-in.tsv.
		for f, ps := range map[string]*[]sip.Packet{"rtp-out.tsv": &ua.Out, "rtp-in.tsv": &ua.In} {
			if *ps, err = sip.ReadPackets(filepath.Join(dir, out+f)); err != nil {
				r.Unread[out+f] = g0a.MaskText(dir, err.Error())
			}
		}
	}
	return r, nil
}

// kept reports whether the file at path has anything in it.
func kept(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Size() > 0
}

// answered returns the queries of dir's queries/queries.jsonl that a
// relay answered, and an error that names each broken line of it.
func answered(dir string) ([]sip.Query, error) {
	b, err := os.ReadFile(filepath.Join(dir, "queries", "queries.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var qs []sip.Query
	var bad []error
	n := 0
	for line := range strings.Lines(string(b)) {
		n++
		var rec queryRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil || !strings.HasSuffix(line, "\n") {
			err = cmp.Or(err, errors.New("no newline"))
			bad = append(bad, fmt.Errorf("line %d: %w", n, err))
			continue
		}
		if rec.Refused == "" && rec.Error == "" && len(rec.Reply) > 0 {
			qs = append(qs, sip.Query{Relay: rec.Relay, CallID: rec.CallID, Reply: rec.Reply})
		}
	}
	return qs, errors.Join(bad...)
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
