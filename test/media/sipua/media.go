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
	"errors"
	"io"
	"net"
	"time"

	"github.com/thc1006/dra-voip/test/media/playfile"
)

// A media sends a UA's play file to its peer while the SDPs let it, and
// records the RTP that comes, on one RTP socket.
type media struct {
	conn     *net.UDPConn
	snd      *sender
	peer     *net.UDPAddr
	pt       int
	stop     context.CancelFunc // ends the sending, if on
	sent     chan error
	err      error
	endRecv  context.CancelFunc
	recorded chan recording
}

type recording struct {
	pcm []int16
	err error
}

// newMedia starts recording on conn into in; the sender logs into out. The
// recording is no longer than play, which outlasts any call.
func newMedia(conn *net.UDPConn, play playfile.Spec, out, in io.Writer) *media {
	ctx, cancel := context.WithCancel(context.Background())
	m := &media{conn: conn, snd: newSender(conn, play, out), sent: make(chan error, 1), endRecv: cancel, recorded: make(chan recording, 1)}
	go func() {
		pcm, err := record(ctx, conn, in, play.Seconds*playfile.PeriodSamples)
		m.recorded <- recording{pcm, err}
	}()
	return m
}

func (m *media) port() int { return m.conn.LocalAddr().(*net.UDPAddr).Port }

// set sends to peer with payload type pt from now on, or stops sending. The
// play file goes on where it stopped, so the stream keeps its SSRC, sequence
// numbers and timestamps.
func (m *media) set(on bool, peer *net.UDPAddr, pt int) {
	if m.stop != nil {
		if on && peer.String() == m.peer.String() && pt == m.pt {
			return
		}
		m.stop()
		m.err = errors.Join(m.err, <-m.sent)
		m.stop = nil
	}
	if !on {
		return
	}
	var ctx context.Context
	ctx, m.stop = context.WithCancel(context.Background())
	m.peer, m.pt = peer, pt
	go func() { m.sent <- m.snd.send(ctx, peer, pt, time.Now()) }()
}

// close stops the sending and the recording, and returns the recording.
func (m *media) close() ([]int16, error) {
	m.set(false, nil, 0)
	m.endRecv()
	r := <-m.recorded
	return r.pcm, errors.Join(m.err, r.err)
}
