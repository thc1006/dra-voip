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

package capture

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/pcapgo"
)

// LastRecordTime returns the capture time of the last complete record of
// a pcap or pcapng file, and false if it has none. A record cut short at
// the end of the file does not count.
func LastRecordTime(path string) (time.Time, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, false, err
	}
	defer func() { _ = f.Close() }() // read-only
	br := bufio.NewReader(f)
	magic, err := br.Peek(4)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("%s: not a capture file: %w", path, err)
	}
	var next func() (gopacket.CaptureInfo, error)
	if bytes.Equal(magic, pcapngMagic) {
		nr, err := pcapgo.NewNgReader(br, pcapgo.NgReaderOptions{WantMixedLinkType: true})
		if err != nil {
			return time.Time{}, false, fmt.Errorf("%s: %w", path, err)
		}
		next = func() (gopacket.CaptureInfo, error) { _, ci, err := nr.ReadPacketData(); return ci, err }
	} else {
		pr, err := pcapgo.NewReader(br)
		if err != nil {
			return time.Time{}, false, fmt.Errorf("%s: %w", path, err)
		}
		next = func() (gopacket.CaptureInfo, error) { _, ci, err := pr.ReadPacketData(); return ci, err }
	}
	var last time.Time
	found := false
	for {
		ci, err := next()
		switch {
		case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
			return last, found, nil
		case err != nil:
			return time.Time{}, false, fmt.Errorf("%s: %w", path, err)
		}
		last, found = ci.Timestamp, true
	}
}
