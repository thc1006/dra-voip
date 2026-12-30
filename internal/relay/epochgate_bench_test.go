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

package relay

import (
	"bufio"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/journal"
)

// BenchmarkEpochGate starts b.N calls at a fixed rate, each an offer, an
// answer and a delete one after the other, as Kamailio does, and reports how
// long Kamailio waits for a reply, how many replies are errors, and the
// journal's syncs. The RTPengine behind the gate answers at once, so the
// times are the gate's and its journal's, on the disk of TMPDIR.
func BenchmarkEpochGate(b *testing.B) {
	for _, rate := range []int{10, 30, 100} {
		b.Run(fmt.Sprintf("calls/s=%d", rate), func(b *testing.B) {
			epoch, err := ids.ParseEpochID(testEpoch)
			if err != nil {
				b.Fatal(err)
			}
			// b.TempDir would take GOTMPDIR before TMPDIR.
			dir, err := os.MkdirTemp("", "epochgate-")
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = os.RemoveAll(dir) })
			j, err := journal.Create(filepath.Join(dir, "journal"), journal.Size)
			if err != nil {
				b.Fatal(err)
			}
			defer func() { _ = j.Close() }()
			conn, backend := net.Pipe()
			defer func() { _ = conn.Close() }()
			go func() {
				for r := bufio.NewReader(backend); ; {
					cookie, _, err := readNG(r)
					if err != nil {
						return
					}
					_, _ = backend.Write(encodeNG(cookie, dict{{"result", "ok"}}))
				}
			}()
			udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				b.Fatal(err)
			}
			defer func() { _ = udp.Close() }()
			g := newEpochGate(claimUID, epoch, ngBackend{conn, bufio.NewReader(conn), slog.New(slog.NewTextHandler(io.Discard, nil))}, j)
			ended := make(chan error, 1)
			go func() { ended <- serveNG(udp, g.backend.log, g.deadline, g.handle) }()

			var mu sync.Mutex
			var waits []time.Duration
			var failed int
			var wg sync.WaitGroup
			tick := time.NewTicker(time.Second / time.Duration(rate))
			defer tick.Stop()
			for i := range b.N {
				<-tick.C
				wg.Go(func() {
					c, err := net.DialUDP("udp4", nil, udp.LocalAddr().(*net.UDPAddr))
					if err != nil {
						b.Error(err)
						return
					}
					defer func() { _ = c.Close() }()
					buf := make([]byte, maxIngress)
					ok := true
					for _, cmd := range []string{"offer", "answer", "delete"} {
						// Kamailio sends only a delete after a failed offer.
						if !ok && cmd == "answer" {
							continue
						}
						req := withKey(withKey(withKey(testOffer, "command", cmd), "call-id", fmt.Sprint("c", i)), "dra-request-id", fmt.Sprint(cmd, i))
						sent := time.Now()
						_, _ = c.Write(encodeNG("k", withKey(req, "to-tag", "t1")))
						_ = c.SetReadDeadline(sent.Add(10 * time.Second))
						n, err := c.Read(buf)
						ok = err == nil && strings.Contains(string(buf[:n]), "6:result2:ok")
						mu.Lock()
						waits = append(waits, time.Since(sent))
						if !ok {
							failed++
						}
						mu.Unlock()
					}
				})
			}
			wg.Wait()
			select {
			case err := <-ended:
				b.Fatalf("the gate ended: %v", err)
			default:
			}
			slices.Sort(waits)
			for _, p := range []int{50, 99, 100} {
				b.ReportMetric(float64(waits[(len(waits)-1)*p/100].Microseconds())/1000, fmt.Sprintf("p%d-ms", p))
			}
			b.ReportMetric(float64(failed), "errors")
			g.mu.Lock()
			st := j.Stats()
			g.mu.Unlock()
			b.ReportMetric(float64(st.Syncs), "syncs")
			b.ReportMetric(float64(st.SyncTime.Microseconds())/1000/float64(st.Syncs), "ms/sync")
			b.ReportMetric(0, "ns/op")
		})
	}
}
