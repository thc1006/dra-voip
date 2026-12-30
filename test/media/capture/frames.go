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
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"

	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"
)

// Frame is one Ethernet frame, with its capture time and addresses.
type Frame struct {
	At       time.Time
	Dst, Src net.HardwareAddr
	Data     []byte // all of it, addresses too
}

// ReadFrames returns the frames of an Ethernet pcap file. Unlike ReadUDP,
// it fails on a file cut inside a record.
func ReadFrames(path string) ([]Frame, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read-only
	pr, err := pcapgo.NewReader(bufio.NewReader(f))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if lt := pr.LinkType(); lt != layers.LinkTypeEthernet {
		return nil, fmt.Errorf("%s: link type %v is not Ethernet", path, lt)
	}
	var out []Frame
	for {
		data, ci, err := pr.ReadPacketData()
		switch {
		// A record header with no data after it also reads as io.EOF.
		case errors.Is(err, io.EOF) && ci.CaptureLength == 0:
			return out, nil
		case err != nil:
			return nil, fmt.Errorf("%s: frame %d: %w", path, len(out)+1, err)
		case len(data) < 14:
			return nil, fmt.Errorf("%s: frame %d ends inside its Ethernet header", path, len(out)+1)
		}
		out = append(out, Frame{At: ci.Timestamp, Dst: data[:6], Src: data[6:12], Data: data})
	}
}
