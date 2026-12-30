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

package sip

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// playSeconds is the length of sipua's play file.
const playSeconds = 3900

// ReadM13 judges M13 by the run in dir, with the batch of environment env
// of the approved oracle sha.
func ReadM13(dir, sha, env string) ([]g1.Observation, []string, error) {
	return readQueried(dir, sha, env, M13)
}

// ReadM09P2 judges variant of M09's codec change as ReadM13 does M13.
func ReadM09P2(dir, sha, env, variant string) ([]g1.Observation, []string, error) {
	if _, ok := m09P2Codes[variant]; !ok {
		return nil, nil, fmt.Errorf("M09 has no variant %q", variant)
	}
	return readQueried(dir, sha, env, func(r Run, queries []Query) ([]g1.Observation, []string) {
		obs, notes := M09P2(r, variant, queries)
		var before, after string
		read := evidence{dir, r.Unread}.read
		read("kamailio-boot-before.txt", boot(&before))
		read("kamailio-boot-after.txt", boot(&after))
		var first, last map[string]int32
		read("kamailio-pods-before.json", restarts(&first))
		read("kamailio-pods-after.json", restarts(&last))
		if variant != "restart" {
			return append(obs, r.unrestarted(first, last, false, [2]string{before, after})), notes
		}
		var x restart
		read("restart.json", parse(&x))
		return append(obs, r.unrestarted(first, last, true, [2]string{before, x.Before}, [2]string{x.After, after}), r.restarted(x)), notes
	})
}

// ReadNG14 judges NG14's variant cancel as ReadM13 does M13.
func ReadNG14(dir, sha, env string) ([]g1.Observation, []string, error) {
	return readQueried(dir, sha, env, NG14)
}

// readQueried judges, by judge, the run in dir with its queries.
func readQueried(dir, sha, env string, judge func(Run, []Query) ([]g1.Observation, []string)) ([]g1.Observation, []string, error) {
	r, err := ReadRun(dir, sha, env)
	if err != nil {
		return nil, nil, err
	}
	queries, err := answered(dir)
	if err != nil {
		r.Unread["queries/queries.jsonl"] = g0a.MaskText(dir, err.Error())
	}
	obs, notes := judge(r, queries)
	return obs, notes, nil
}

// ReadNG13 judges NG13 as ReadM13 does M13.
func ReadNG13(dir, sha, env string) ([]g1.Observation, []string, error) {
	r, err := ReadRun(dir, sha, env)
	if err != nil {
		return nil, nil, err
	}
	obs, notes := NG13(r)
	return obs, notes, nil
}

// ReadM09 judges M09-MVP as ReadM13 does M13.
func ReadM09(dir, sha, env string) ([]g1.Observation, []string, error) {
	r, err := ReadRun(dir, sha, env)
	if err != nil {
		return nil, nil, err
	}
	obs, notes := M09(r)
	return obs, notes, nil
}

// ReadM06Long judges M06's variant long as ReadM13 does M13.
func ReadM06Long(dir, sha, env string) ([]g1.Observation, []string, error) {
	r, err := ReadRun(dir, sha, env)
	if err != nil {
		return nil, nil, err
	}
	obs, notes := M06Long(r)
	return obs, notes, nil
}

// ReadRun reads the run that sipcase and its driver left in dir, with the
// batch of environment env of the approved oracle sha. The Run's Unread
// names each file that it cannot read.
func ReadRun(dir, sha, env string) (Run, error) {
	return readRun(dir, dir, "ua-a", "ua-b", sha, env)
}

// ReadCall reads, as ReadRun does, one call of a run whose UAs had several at
// a time: call is the directory of the call's UAs in dir, and the run's
// Bridge has the SIP of no other call. Unread names the UAs' files by their
// path in call.
func ReadCall(dir, call, caller, callee, sha, env string) (Run, error) {
	r, err := readRun(dir, filepath.Join(dir, call), caller, callee, sha, env)
	if err != nil {
		return Run{}, err
	}
	// With several calls, which splitCalls puts into calls, sipua marks each
	// play file with the call's name too.
	if filepath.Base(filepath.Dir(call)) == "calls" {
		for _, ua := range []*UA{&r.A, &r.B} {
			ua.Play.UA += "/" + filepath.Base(call)
		}
	}
	id, err := placed(filepath.Join(dir, call, caller, "out", "steps.jsonl"))
	if err != nil {
		r.Bridge, r.Unread["capture/bridge.pcap"] = nil, "which call to read: "+g0a.MaskText(dir, err.Error())
		return r, nil
	}
	r.Bridge = slices.DeleteFunc(r.Bridge, func(u capture.UDP) bool {
		m, err := sipmsg.Parse(u.Payload)
		return err == nil && m.CallID != id
	})
	return r, nil
}

// placed returns the Call-ID of the call that the UA that wrote the
// steps.jsonl at path placed.
func placed(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(b)) {
		var s struct{ Action, CallID string }
		if json.Unmarshal([]byte(line), &s) == nil && s.Action == "invite" && s.CallID != "" {
			return s.CallID, nil
		}
	}
	return "", fmt.Errorf("%s: no invite step with a Call-ID", path)
}

// readRun reads the run in dir of the call from caller to callee, whose
// files are in uas.
func readRun(dir, uas, caller, callee, sha, env string) (Run, error) {
	p, err := oracle.LoadByHash(sha)
	if err != nil {
		return Run{}, err
	}
	r := Run{Params: p, Journals: map[string][]journal.Record{}, Unread: map[string]string{}}
	if r.Batch, err = p.Batch(env); err != nil {
		return Run{}, err
	}
	read := evidence{dir, r.Unread}.read
	read("topology.json", func(path string) error {
		err := parse(&r.Topology)(path)
		_, aerr := r.Topology.UA(caller)
		_, berr := r.Topology.UA(callee)
		return cmp.Or(err, aerr, berr)
	})
	var epochs v1alpha1.RelayEpochList
	read("relayepochs.json", parse(&epochs))
	r.Epochs = epochs.Items
	read("blockquarantines.json", func(string) (err error) {
		r.Quarantines, err = g2.ReadQuarantines(dir)
		return err
	})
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
		read("capture/relay.pcap", func(path string) error {
			var st capture.Stats
			var err error
			r.OnRelay, st, err = capture.ReadUDP(path)
			return cmp.Or(err, st.Lost())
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
	ofUAs := evidence{uas, r.Unread}
	for name, ua := range map[string]*UA{caller: &r.A, callee: &r.B} {
		u, _ := r.Topology.UA(name)
		*ua = ofUAs.ua(name)
		ua.Play = playfile.Spec{UA: name, Freq: tone.Frequencies[u.Tone], Amplitude: g0a.ToneAmplitude, Seconds: playSeconds}
		out := name + "/out/"
		ofUAs.read(out+"recv.wav", func(path string) (err error) {
			_, ua.WAV, err = wav.Read(path)
			return err
		})
		// A UA that sent or got no RTP has an empty rtp-out.tsv or rtp-in.tsv.
		for f, ps := range map[string]*[]Packet{"rtp-out.tsv": &ua.Out, "rtp-in.tsv": &ua.In} {
			if *ps, err = ReadPackets(filepath.Join(uas, out+f)); err != nil {
				r.Unread[out+f] = g0a.MaskText(dir, err.Error())
			}
		}
	}
	// On kind the UAs share the host's clock.
	if env != "g0b" {
		return r, nil
	}
	for _, ua := range []UA{r.A, r.B} {
		off := anyClock
		read(clockRecords[ua.Name], func(path string) (err error) {
			off, err = clockOff(path, ua.times())
			return err
		})
		r.Clock += off
	}
	return r, nil
}

// parse returns a reader of the JSON file at a path into v.
func parse(v any) func(path string) error {
	return func(path string) error {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return json.Unmarshal(b, v)
	}
}

// evidence is a directory of evidence, and why files of it could not be
// read.
type evidence struct {
	dir    string
	unread map[string]string
}

// read gives f the path of the file name, or notes why it could not read
// the file.
func (e evidence) read(name string, f func(path string) error) {
	path := filepath.Join(e.dir, name)
	if !kept(path) {
		e.unread[name] = "missing or empty"
	} else if err := f(path); err != nil {
		e.unread[name] = g0a.MaskText(e.dir, err.Error())
	}
}

// ua reads the exit status and the sip.log of UA name, and when the driver
// stopped it.
func (e evidence) ua(name string) UA {
	u := UA{Name: name}
	e.read(name+"/out/exit-status", func(path string) error {
		b, err := os.ReadFile(path)
		u.Exit = strings.TrimSpace(string(b))
		return err
	})
	// Only a UA that the driver stopped has it.
	stopped := name + "/stopped"
	if _, err := os.Stat(filepath.Join(e.dir, stopped)); !errors.Is(err, os.ErrNotExist) {
		e.read(stopped, func(path string) error {
			b, err := os.ReadFile(path)
			if err == nil {
				u.Stopped, err = time.Parse(time.RFC3339Nano, strings.TrimSpace(string(b)))
			}
			return err
		})
	}
	e.read(name+"/out/sip.log", func(path string) (err error) {
		u.SIP, err = ReadSIPLog(path)
		return err
	})
	return u
}

// kept reports whether the file at path has anything in it.
func kept(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Size() > 0
}

// answered returns the queries of dir's queries/queries.jsonl that a
// relay answered, and an error that names each broken line of it.
func answered(dir string) ([]Query, error) {
	b, err := os.ReadFile(filepath.Join(dir, "queries", "queries.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var qs []Query
	var bad []error
	n := 0
	for line := range strings.Lines(string(b)) {
		n++
		var rec struct {
			Relay, CallID, Refused, Error string
			Reply                         []byte
			At                            time.Time
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil || !strings.HasSuffix(line, "\n") {
			err = cmp.Or(err, errors.New("no newline"))
			bad = append(bad, fmt.Errorf("line %d: %w", n, err))
			continue
		}
		if rec.Refused == "" && rec.Error == "" && len(rec.Reply) > 0 {
			qs = append(qs, Query{Relay: rec.Relay, CallID: rec.CallID, Reply: rec.Reply, At: rec.At})
		}
	}
	return qs, errors.Join(bad...)
}
