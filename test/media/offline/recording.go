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

package offline

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/pjlog"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// anchorVoids are the keys of anchors.Find's voids.
var anchorVoids = map[string]judge.Key{
	"no anchor":                           judge.DerivationNoAnchor,
	"two mid-batch reads between anchors": judge.DerivationMidBatchReads,
}

// recording judges the recording of d's receiver in run directory dir:
// its length against pjsua.log, within b's tolerance, and its anchors.
// bye is the call's first BYE. It also returns what audio needs of the
// recording. A file missing or not read leaves what
// needs it void under observation-requirement/input, which no item
// declares; only the files read give the reasons of what they show.
func recording(dir string, d judge.Direction, b oracle.Batch, bye time.Time) (analysis.Direction, []judge.Judgment, heard) {
	out := filepath.Join(dir, d.To, "out")
	evidence := []string{d.To + "-wav", d.To + "-log", d.To + "-wav-poll"}
	length := judge.Judgment{Direction: d, Kind: judge.RecordingLength, Result: judge.Holds, Evidence: evidence}
	anchor := judge.Judgment{Direction: d, Kind: judge.WAVAnchors, Result: judge.Holds, Evidence: evidence}
	input := func(err error) string {
		text := err.Error()
		if pe := (*fs.PathError)(nil); errors.As(err, &pe) {
			text = filepath.Base(pe.Path) + ": " + pe.Err.Error()
		}
		return judge.ObservationInput.Reason(d.To + "/out/" + text)
	}

	reads, pollErr := g0a.ReadPolls(out)
	// The log has no date: it takes the BYE's, or else the last poll's.
	ref := bye
	if ref.IsZero() && len(reads) > 0 {
		ref = time.Unix(0, reads[len(reads)-1].End).UTC()
	}
	var w0, disc, destroy time.Time
	lines, logErr := readLog(out, "pjsua.log", ref)
	if logErr == nil {
		w0, _ = pjlog.W0(lines)
		disc, _ = pjlog.Disconnect(lines, g0a.RecFile)
		destroy, _ = pjlog.Destroy(lines)
	}
	var disconnect int64
	if !disc.IsZero() {
		disconnect = disc.UnixNano()
	}
	r := anchors.Find(reads, disconnect)
	switch {
	case pollErr != nil:
		anchor.Result, anchor.Reasons = judge.Void, []string{input(pollErr)}
	case logErr != nil:
		anchor.Result, anchor.Reasons = judge.Void, []string{input(logErr)}
	case r.Void != "":
		anchor.Result, anchor.Reasons = judge.Void, []string{anchorVoids[r.Void].Reason(r.Void)}
	}

	var size int64
	st, statErr := os.Stat(filepath.Join(out, "rec.wav"))
	if statErr == nil {
		size = st.Size()
	}
	info, samples, _ := wav.Read(filepath.Join(out, "rec.wav"))
	l := align.RecordingLength(info, size, destroy, disc, w0, bye)
	why := l.Check(ms(b.RecordingLengthMs.Lo), ms(b.RecordingLengthMs.Hi))
	reason := judge.Key(why).Reason(fmt.Sprintf("%v long, %v off the log", l.Duration, l.MinusDisconnect))
	switch {
	case statErr != nil:
		reason = input(statErr)
	case logErr != nil && why != string(judge.DerivationWAVStructure):
		reason = input(logErr)
	case l.Void != "":
		reason = judge.Key(why).Reason("no length to check")
	}
	if why != "" || statErr != nil || logErr != nil {
		length.Result, length.Reasons = judge.Void, []string{reason}
	}
	m := analysis.Direction{Direction: d, LengthMinusDisconnectMs: float64(l.MinusDisconnect) / float64(time.Millisecond), ReceivingVM: "not covered"}
	return m, []judge.Judgment{length, anchor}, heard{wav: samples, r: r, reads: reads, jb: pjlog.JBEvents(lines), restarts: pjlog.JBRestarts(lines), discards: pjlog.JBDiscards(lines), lost: pjlog.FrameLost(lines), disc: disc, w0: w0, length: l}
}

// readLog parses the log name in a UA's out directory, dated by ref.
func readLog(out, name string, ref time.Time) ([]pjlog.Line, error) {
	if ref.IsZero() {
		return nil, errors.New(name + ": no BYE and no poll to date it by")
	}
	f, err := os.Open(filepath.Join(out, name))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	lines, err := pjlog.Parse(f, ref)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return lines, nil
}

// ms is v ms as a duration.
func ms(v float64) time.Duration { return time.Duration(v * float64(time.Millisecond)) }
