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

	"github.com/gopacket/gopacket/pcapgo"
)

const pcapHeaderLen = 24

// ErrNoDataYet is a pcap file read from offset 0 before its header is all
// there; the caller retries later.
var ErrNoDataYet = errors.New("capture: no complete pcap header yet")

// ReadUDPFrom reads the pcap records from byte offset off on, where off is 0
// or the next of an earlier call, for a file that is still being written.
// next is the end of the last complete record; a record cut short is left for
// the next call and sets Stats.IncompleteTail. Fragments split across calls
// count as dropped. pcapng is not supported.
func ReadUDPFrom(path string, off int64) (udps []UDP, st Stats, next int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, Stats{}, 0, err
	}
	defer func() { _ = f.Close() }() // read-only
	hdr := make([]byte, pcapHeaderLen)
	n, err := io.ReadFull(f, hdr)
	if n >= len(pcapngMagic) && bytes.Equal(hdr[:len(pcapngMagic)], pcapngMagic) {
		return nil, Stats{}, 0, fmt.Errorf("%s: pcapng cannot be read from an offset", path)
	}
	if off == 0 && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)) {
		return nil, Stats{}, 0, fmt.Errorf("%s: %w", path, ErrNoDataYet)
	}
	if err != nil {
		return nil, Stats{}, 0, fmt.Errorf("%s: %w", path, err)
	}
	start := max(off, pcapHeaderLen)
	fi, err := f.Stat()
	if err != nil {
		return nil, Stats{}, 0, err
	}
	if (off != 0 && off < pcapHeaderLen) || start > fi.Size() {
		return nil, Stats{}, 0, fmt.Errorf("%s: offset %d is not after the header and within the %d-byte file", path, off, fi.Size())
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil, Stats{}, 0, err
	}
	pr, err := pcapgo.NewReader(io.MultiReader(bytes.NewReader(hdr), bufio.NewReader(f)))
	if err != nil {
		return nil, Stats{}, 0, fmt.Errorf("%s: %w", path, err)
	}
	if err := checkLinkType(pr.LinkType()); err != nil {
		return nil, Stats{}, 0, fmt.Errorf("%s: %w", path, err)
	}
	st = Stats{LinkType: pr.LinkType().String(), Snaplen: pr.Snaplen()}
	udps, n2, err := readRecords(pr, &st)
	if err != nil {
		return nil, Stats{}, 0, fmt.Errorf("%s: %w", path, err)
	}
	return udps, st, start + n2, nil
}
