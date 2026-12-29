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
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/rtp"
)

// slowLog is a log whose writes take 5 ms.
type slowLog struct{ strings.Builder }

func (l *slowLog) Write(b []byte) (int, error) {
	time.Sleep(5 * time.Millisecond) //nolint:forbidigo // the write's length is the fake's point
	return l.Builder.Write(b)
}

// slowConn is a UDP socket whose writes take 1 ms.
type slowConn struct{ *net.UDPConn }

func (c slowConn) WriteToUDP(b []byte, to *net.UDPAddr) (int, error) {
	time.Sleep(time.Millisecond) //nolint:forbidigo // the write's length is the fake's point
	return c.UDPConn.WriteToUDP(b, to)
}

// refusingConn fails its first writes with errs and keeps the packets of the rest.
type refusingConn struct {
	errs []error
	sent [][]byte
}

func (c *refusingConn) LocalAddr() net.Addr { return &net.UDPAddr{} }

func (c *refusingConn) WriteToUDP(b []byte, _ *net.UDPAddr) (int, error) {
	if len(c.errs) > 0 {
		err := c.errs[0]
		c.errs = c.errs[1:]
		return 0, &net.OpError{Op: "write", Net: "udp", Err: os.NewSyscallError("sendto", err)}
	}
	c.sent = append(c.sent, b)
	return len(b), nil
}

func TestSendRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		errs []error
		want error
		sent int
	}{
		{name: "one EPERM", errs: []error{syscall.EPERM}, sent: 50},
		{name: "two EPERMs", errs: []error{syscall.EPERM, syscall.EPERM}, want: syscall.EPERM},
		{name: "another error", errs: []error{syscall.ENETUNREACH}, want: syscall.ENETUNREACH},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := &refusingConn{errs: tc.errs}
			var log strings.Builder
			s := newSender(conn, playfile.Spec{UA: "ua-a", Freq: 400, Amplitude: 8000, Seconds: 1}, &log)
			seq := s.seq
			synctest.Test(t, func(t *testing.T) {
				if err := s.send(t.Context(), &net.UDPAddr{}, 0, time.Now()); !errors.Is(err, tc.want) {
					t.Errorf("send() = %v, want %v", err, tc.want)
				}
			})
			lines := slices.Collect(strings.Lines(log.String()))
			if len(conn.sent) != tc.sent || len(lines) != tc.sent {
				t.Fatalf("%d packets sent and %d logged, want %d of each", len(conn.sent), len(lines), tc.sent)
			}
			for i, p := range conn.sent {
				h, _, err := rtp.Parse(p)
				logged := strings.Split(lines[i], "\t")[4]
				if want := seq + uint16(i); err != nil || h.Seq != want || logged != fmt.Sprint(want) {
					t.Errorf("packet %d has sequence %d, logged as %s, %v; want %d", i, h.Seq, logged, err, want)
				}
			}
		})
	}
}

// A UA of many calls has a sender for each, most of which wait or end long
// before their play file does.
func TestSenderMemory(t *testing.T) {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	s := newSender(&refusingConn{}, playfile.Spec{UA: "ua-a", Freq: 400, Amplitude: 8000, Seconds: 3900}, io.Discard)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
		defer cancel()
		if err := s.send(ctx, &net.UDPAddr{}, 0, time.Now()); err != nil {
			t.Fatal(err)
		}
	})
	runtime.ReadMemStats(&after)
	if got := after.TotalAlloc - before.TotalAlloc; got > 1<<20 {
		t.Errorf("1.5 s of a play file of 3900 s took %d bytes, want at most 1 MiB", got)
	}
}

func TestSendPlayFile(t *testing.T) {
	rx, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rx.Close() }()
	tx, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Close() }()
	play := playfile.Spec{UA: "ua-a", Freq: 400, Amplitude: 8000, Seconds: 2}
	// Each line takes 5 ms to write, which must not delay the next packet,
	// and each packet 1 ms, which must not delay its line's time.
	var log slowLog
	s := newSender(slowConn{tx}, play, &log)
	var starts [2]time.Time
	synctest.Test(t, func(t *testing.T) {
		// Media stops after five frames and starts again a second later, in PCMA.
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(90*time.Millisecond, cancel)
		starts = [2]time.Time{time.Now(), time.Now().Add(time.Second)}
		for i, start := range starts {
			if err := s.send(ctx, rx.LocalAddr().(*net.UDPAddr), 8*i, start); err != nil {
				t.Fatal(err)
			}
			ctx = t.Context()
		}
	})
	pcm := playfile.Build(play)
	lines := strings.Split(strings.TrimSuffix(log.String(), "\n"), "\n")
	buf := make([]byte, 2048)
	var first rtp.Header
	for i := range 100 {
		_ = rx.SetReadDeadline(time.Now().Add(30 * time.Second))
		n, err := rx.Read(buf)
		if err != nil {
			t.Fatalf("packet %d: %v", i, err)
		}
		h, payload, err := rtp.Parse(buf[:n])
		if i == 0 {
			first = h
		}
		at := starts[0].Add(time.Duration(i) * 20 * time.Millisecond)
		if i >= 5 {
			at = starts[1].Add(time.Duration(i-5) * 20 * time.Millisecond)
		}
		marker := i == 0 || i == 5
		pt, encode := uint8(0), g711.EncodeULaw
		if i >= 5 {
			pt, encode = 8, g711.EncodeALaw
		}
		var frame []byte
		for _, x := range pcm[160*i : 160*(i+1)] {
			frame = append(frame, encode(x))
		}
		switch {
		case err != nil || h.PayloadType != pt || h.SSRC != first.SSRC || h.Marker != marker:
			t.Errorf("packet %d: %+v, %v; want payload type %d of one SSRC, marker %v", i, h, err, pt, marker)
		case h.Seq != first.Seq+uint16(i) || h.Timestamp != first.Timestamp+uint32(160*i):
			t.Errorf("packet %d: sequence %d, timestamp %d; want %d and %d", i, h.Seq, h.Timestamp, first.Seq+uint16(i), first.Timestamp+uint32(160*i))
		case string(payload) != string(frame):
			t.Errorf("packet %d: payload is not frame %d of the play file", i, i)
		case !strings.HasPrefix(lines[i], at.UTC().Format(time.RFC3339Nano)+"\t") ||
			!strings.HasSuffix(lines[i], fmt.Sprintf("\t%d\t%d\t%d\t%d\t%t\t%x", h.SSRC, h.Seq, h.Timestamp, pt, marker, sha256.Sum256(payload))):
			t.Errorf("rtp-out.tsv line %d = %q, want it sent at %v with the packet's header and payload hash", i, lines[i], at)
		}
	}
	if len(lines) != 100 {
		t.Errorf("rtp-out.tsv has %d lines, want 100", len(lines))
	}
}
