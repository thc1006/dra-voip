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

package align

import (
	"time"

	"github.com/thc1006/dra-voip/test/media/wav"
)

const (
	// frame is the bridge's ptime.
	frame = 20 * time.Millisecond
	// maxEndGap is 2 ms, the longest seen with an extra frame, plus the log's 1 ms.
	maxEndGap = 3 * time.Millisecond
)

// Length is a recording's length against the log.
type Length struct {
	// Frames is DataBytes over BlockAlign; Duration is Frames over the
	// sample rate.
	Frames   int64
	Duration time.Duration
	// MinusDisconnect is Duration minus (recorder disconnect minus w0);
	// MinusBye is Duration minus (BYE minus w0), a cross check.
	MinusDisconnect time.Duration
	MinusBye        time.Duration
	HasBye          bool
	// Extra is a frame the recorder got while pjsua destroyed the stream, or 0.
	Extra time.Duration
	// Void is the reason the length cannot be checked, or "": the first
	// of a bad structure, no w0 line and no recorder disconnect line.
	Void string
}

// RecordingLength measures a recording from the header wav.Read returned,
// whether or not it returned an error, and the file's size in bytes. Only
// the 44-byte header of pjmedia 2.18's wav_writer, with lengths that match
// the size, is accepted: a writer killed before it closes the file leaves
// both lengths 0. A zero disconnect or w0 means the log has no such line;
// so does a zero destroy, and a zero bye means no BYE. A recorder that
// never joined the call leaves no such line, and the missing w0 is the
// reason given.
func RecordingLength(info wav.Info, fileBytes int64, destroy, disconnect, w0, bye time.Time) Length {
	if wav.CheckPJMedia(info) != nil || int64(info.DataBytes) != fileBytes-info.DataOffset {
		return Length{Void: "derivation/wav-structure"}
	}
	l := Length{Frames: int64(info.DataBytes / uint32(info.BlockAlign))}
	l.Duration = time.Duration(l.Frames) * time.Second / time.Duration(info.SampleRate)
	switch {
	case w0.IsZero():
		l.Void = "observation-requirement/w0-log"
		return l
	case disconnect.IsZero():
		l.Void = "observation-requirement/disconnect-log"
		return l
	}
	l.MinusDisconnect = l.Duration - disconnect.Sub(w0)
	if gap := disconnect.Sub(destroy); gap >= 0 && gap <= maxEndGap && l.MinusDisconnect >= frame/2 {
		l.Extra = frame
	}
	if !bye.IsZero() {
		l.MinusBye, l.HasBye = l.Duration-bye.Sub(w0), true
	}
	return l
}

// Check returns the reason the length voids the direction's audio timing,
// or "" if MinusDisconnect less Extra is from lo to hi.
func (l Length) Check(lo, hi time.Duration) string {
	switch off := l.MinusDisconnect - l.Extra; {
	case l.Void != "":
		return l.Void
	case off < lo || off > hi:
		return "sample-tolerance/recording-length"
	}
	return ""
}
