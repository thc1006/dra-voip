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

package g0a

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/pjlog"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// Check is one smoke check; a nil Err means ok. Detail holds counts worth
// reporting either way.
type Check struct {
	Name   string
	Err    error
	Detail string
}

// CheckUA checks a UA's out directory as the pjsua wrapper left it.
func CheckUA(dir string) []Check {
	read := func(name string) (string, error) {
		b, err := os.ReadFile(filepath.Join(dir, name))
		return string(b), err
	}
	contains := func(file, want string) error {
		s, err := read(file)
		if err == nil && !strings.Contains(s, want) {
			err = fmt.Errorf("%s has no %q", file, want)
		}
		return err
	}
	status, err := read("exit-status")
	if err == nil && strings.TrimSpace(status) != "0" {
		err = fmt.Errorf("exit-status is %q", strings.TrimSpace(status))
	}
	checks := []Check{
		{Name: "pjsua exit", Err: err},
		{Name: "pjsua prompt", Err: contains("stdout.log", ">>> ")},
	}
	// A killed pjsua leaves its log cut short; do not read into it.
	quitErr := errors.New("pjsua did not quit on q")
	if err == nil {
		checks = append(checks,
			Check{Name: "call confirmed", Err: contains("pjsua.log", "state changed to CONFIRMED")},
			Check{Name: "pjsua destroyed", Err: contains("pjsua.log", "PJSUA destroyed")})
	} else {
		checks = append(checks, Check{Name: "call confirmed", Err: quitErr}, Check{Name: "pjsua destroyed", Err: quitErr})
	}
	return append(checks, checkRecording(filepath.Join(dir, "rec.wav")), checkPoll(dir))
}

// checkPoll requires wavpoll's last read to match the size of rec.wav: the
// wrapper stops wavpoll only after pjsua has exited.
func checkPoll(dir string) Check {
	c := Check{Name: "last poll"}
	b, err := os.ReadFile(filepath.Join(dir, "wavpoll.txt"))
	if err != nil {
		c.Err = err
		return c
	}
	reads, err := anchors.ParsePoll(bytes.NewReader(b))
	if err != nil {
		c.Err = fmt.Errorf("wavpoll.txt: %w", err)
		return c
	}
	if len(reads) == 0 {
		c.Err = errors.New("wavpoll.txt has no reads")
		return c
	}
	info, err := os.Stat(filepath.Join(dir, "rec.wav"))
	if err != nil {
		c.Err = err
		return c
	}
	last := reads[len(reads)-1].Size
	if last != info.Size() {
		c.Err = fmt.Errorf("last read %d bytes, rec.wav has %d", last, info.Size())
	}
	c.Detail = fmt.Sprintf("%d reads, last %d bytes", len(reads), last)
	return c
}

// CheckPolls checks the WAV size polls the pjsua wrapper left in a UA's
// out directory: wavpoll exited 0 and its last line is whole. The
// recording anchors need every poll.
func CheckPolls(dir string) Check {
	c := Check{Name: "wav polls"}
	if b, err := os.ReadFile(filepath.Join(dir, "wavpoll-status")); err == nil {
		c.Err = fmt.Errorf("wavpoll exited with %s", strings.TrimSpace(string(b)))
		return c
	}
	reads, err := ReadPolls(dir)
	if err != nil {
		c.Err = err
		return c
	}
	c.Detail = fmt.Sprintf("%d polls", len(reads))
	return c
}

// checkAnchors checks that the polls in a UA's out directory hold an
// ordinary recording anchor and leave its timing judgeable. A size change
// after pjsua.log's recorder disconnect is not an anchor. The detail
// names the excluded anchors and the widest bound on the time between two
// anchors.
func checkAnchors(dir string) Check {
	c := Check{Name: "recording anchors"}
	reads, err := ReadPolls(dir)
	if err != nil {
		c.Err = err
		return c
	}
	r := anchors.Find(reads, recorderDisconnect(dir, reads))
	var widest int64
	for i := 1; i < len(r.Ordinary); i++ {
		widest = max(widest, anchors.Gap(r.Ordinary[i-1], r.Ordinary[i]).Upper)
	}
	var excluded []string
	for _, e := range r.Excluded {
		excluded = append(excluded, fmt.Sprintf("%d bytes: %s", e.At.Size, e.Why))
	}
	c.Detail = fmt.Sprintf("%d anchors, widest gap at most %.1f ms, excluded: %s", len(r.Ordinary), float64(widest)/1e6,
		cmp.Or(strings.Join(excluded, "; "), "none"))
	if r.Void != "" {
		c.Err = errors.New(r.Void)
	}
	return c
}

// recorderDisconnect returns the ns of pjsua.log's recorder disconnect in
// a UA's out directory, dated by reads, its polls; 0 if pjsua.log or the
// line is missing, as when pjsua was killed.
func recorderDisconnect(dir string, reads []anchors.Read) int64 {
	if len(reads) == 0 {
		return 0
	}
	f, err := os.Open(filepath.Join(dir, "pjsua.log"))
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()
	lines, err := pjlog.Parse(f, time.Unix(0, reads[len(reads)-1].End))
	if err != nil {
		return 0
	}
	at, ok := pjlog.Disconnect(lines, RecFile)
	if !ok {
		return 0
	}
	return at.UnixNano()
}

// ReadPolls parses wavpoll.txt in a UA's out directory.
func ReadPolls(dir string) ([]anchors.Read, error) {
	f, err := os.Open(filepath.Join(dir, "wavpoll.txt"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	reads, err := anchors.ParsePoll(f)
	if err != nil {
		return nil, fmt.Errorf("wavpoll.txt: %w", err)
	}
	return reads, nil
}

func checkRecording(path string) Check {
	c := Check{Name: "recording"}
	info, s, err := wav.Read(path)
	if err == nil {
		err = wav.CheckPJMedia(info)
	}
	if err == nil && len(s) == 0 {
		err = errors.New("rec.wav has no samples")
	}
	c.Err, c.Detail = err, fmt.Sprintf("%d samples", len(s))
	return c
}
