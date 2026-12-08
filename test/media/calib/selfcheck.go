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

package calib

import (
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
)

// SelfTest is a made-up run of a baseline item and what a batch's
// tolerances judge of it.
type SelfTest struct {
	CaseID, Variant string
	Judgments       []judge.Judgment
}

// SelfTests judges T8's two pauses under the tolerances of b, a
// candidate, with the checks the analyzer uses, align's Length.Check and
// anchors.Paused: a recording 1.5 s short of the log, and a recorder
// that writes 400 ms late from 1 s on. Each run must come to its item's
// declared void; one that does not shows that b would miss the pause it
// is there to catch, and the candidate must not be written.
func SelfTests(b oracle.Batch) []SelfTest {
	length := judge.Judgment{Kind: judge.RecordingLength, Result: judge.Holds}
	short := align.Length{MinusDisconnect: -1500 * time.Millisecond}
	if why := short.Check(dur(b.RecordingLengthMs.Lo), dur(b.RecordingLengthMs.Hi)); why != "" {
		length.Result, length.Reasons = judge.Void, []string{judge.Key(why).Reason("1.5 s short of the log")}
	}

	const ms = int64(time.Millisecond)
	pauseAt, pause := 1000*ms, 400*ms
	// The recorder writes a batch of 12 callbacks of 20 ms each 240 ms;
	// wavpoll reads the size each 5 ms, and the close adds a part batch.
	var writes []int64
	for w := 100 * ms; w < 3000*ms; w += 240 * ms {
		at := w
		if w >= pauseAt {
			at += pause
		}
		writes = append(writes, at)
	}
	var reads []anchors.Read
	for t := int64(0); t <= 3600*ms; t += 5 * ms {
		n, _ := slices.BinarySearch(writes, t+1)
		reads = append(reads, anchors.Read{Start: t, End: t + ms/10, Size: 44 + 3840*int64(n)})
	}
	last := reads[len(reads)-1]
	reads = append(reads, anchors.Read{Start: last.Start + 5*ms, End: last.End + 5*ms, Size: last.Size + 320})
	gap := judge.Judgment{Kind: judge.WAVAnchors, Result: judge.Holds}
	p := anchors.Paused(anchors.Find(reads, 0), reads, pauseAt, pauseAt+pause, 0, int64(dur(b.AnchorGapMs.Clean.ThresholdMs)))
	if p.Paused {
		gap.Result, gap.Reasons = judge.Void, []string{judge.ToleranceAnchorGap.Reason(p.Why)}
	}
	return []SelfTest{
		{CaseID: "T8", Variant: "1.5s", Judgments: []judge.Judgment{length}},
		{CaseID: "T8", Variant: "400ms", Judgments: []judge.Judgment{gap}},
	}
}
