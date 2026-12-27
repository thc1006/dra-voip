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

package g2

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/thc1006/dra-voip/test/media/capture"
)

// ReadCapture returns the datagrams of dir's capture pcap. It also returns
// an error when the file ends inside a record, has a frame cut short or
// not as many frames as tcpdump captured, or when counts, which is
// g0a.TcpdumpStats or, on lo and any, g0a.TcpdumpLoopbackStats, refuses
// what tcpdump printed, in dir's file stderr. Fragments that were not
// put together are no error, though such a message is not returned.
func ReadCapture(dir, pcap, stderr string, counts func(string) (int, error)) ([]capture.UDP, error) {
	udps, st, err := capture.ReadUDP(filepath.Join(dir, pcap))
	switch {
	case err != nil:
		return udps, err
	case st.IncompleteTail:
		return udps, fmt.Errorf("%s ends inside a record", pcap)
	case st.Truncated > 0:
		return udps, fmt.Errorf("%s has %d frames cut short", pcap, st.Truncated)
	}
	return udps, AllFrames(dir, pcap, stderr, st.Frames, counts)
}

// AllFrames returns an error when counts refuses what tcpdump printed, in
// dir's file stderr, or when tcpdump captured other than frames frames.
func AllFrames(dir, pcap, stderr string, frames int, counts func(string) (int, error)) error {
	b, err := os.ReadFile(filepath.Join(dir, stderr))
	if err != nil {
		return err
	}
	captured, err := counts(string(b))
	if err != nil {
		return fmt.Errorf("%s: %w", pcap, err)
	}
	if captured != frames {
		return fmt.Errorf("tcpdump captured %d frames, %s holds %d", captured, pcap, frames)
	}
	return nil
}
