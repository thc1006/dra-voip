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

package sipua

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/thc1006/dra-voip/test/media/rtp"
)

// record reads RTP on conn until ctx ends, writes a line of rtp-in.tsv to
// log for each packet, with the columns of rtp-out.tsv and the time it
// came, and returns the PCMU and PCMA audio laid out by RTP timestamp from
// the first packet, frames that never came silent, up to most samples.
// Packets of another SSRC than the first, before its first timestamp or past
// most samples are logged only.
func record(ctx context.Context, conn *net.UDPConn, log io.Writer, most int) ([]int16, error) {
	stop := context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Now()) })
	defer stop()
	var pcm []int16
	var first rtp.Header
	buf := make([]byte, 2048)
	for {
		n, from, err := conn.ReadFromUDP(buf)
		at := time.Now()
		if ctx.Err() != nil {
			return pcm, nil
		}
		if err != nil {
			return pcm, err
		}
		h, payload, err := rtp.Parse(buf[:n])
		if err != nil {
			continue
		}
		sum := sha256.Sum256(payload)
		_, _ = fmt.Fprintf(log, "%s\t%s\t%s\t%d\t%d\t%d\t%d\t%t\t%x\n", at.UTC().Format(time.RFC3339Nano),
			from, conn.LocalAddr(), h.SSRC, h.Seq, h.Timestamp, h.PayloadType, h.Marker, sum)
		if pcm == nil {
			first, pcm = h, []int16{}
		}
		off := int(int32(h.Timestamp - first.Timestamp))
		c, ok := codecs[int(h.PayloadType)]
		end := off + len(payload)
		if h.SSRC != first.SSRC || !ok || off < 0 || end > most {
			continue
		}
		if end > len(pcm) {
			pcm = append(pcm, make([]int16, end-len(pcm))...)
		}
		for i, b := range payload {
			pcm[off+i] = c.decode(b)
		}
	}
}
