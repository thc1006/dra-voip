//go:build linux && rtpengine263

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
	"errors"
	"log/slog"
	"net"
	"time"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/journal"
)

// drainList is how many calls the barrier's list asks for, more than the
// tests place.
const drainList = 1000

// ServeEpochGate runs the gate of claim and epoch on udp, with a journal of
// size bytes at path, against RTPengine's TCP NG listener on backend, until
// either fails. Once the journal is full it drains as Serve does, and returns
// nil when the journal is sealed. It is only for the rtpengine263 tests, which
// put the gate between Kamailio and a real RTPengine; no other build has it.
func ServeEpochGate(udp *net.UDPConn, backend net.Conn, claim, epoch, path string, size int64, log *slog.Logger) error {
	id, err := ids.ParseEpochID(epoch)
	if err != nil {
		return err
	}
	j, err := journal.Create(path, size)
	if err != nil {
		return err
	}
	defer func() { _ = j.Close() }()
	g := newEpochGate(claim, id, ngBackend{backend, bufio.NewReader(backend), log}, j)
	// A busy disk can hold the journal's fsync past 500 ms. 4 s stays
	// below Kamailio's five tries of 1000 ms.
	g.deadline = 4 * time.Second
	ended := make(chan error, 1)
	go func() { ended <- serveNG(udp, log, g.deadline, g.handle) }()
	select {
	case err := <-ended:
		return err
	case <-g.full:
		closeLogged(g, epoch, log)
	}
	for {
		_, _, ok, err := g.drained(drainList)
		if ok || err != nil {
			_ = udp.Close()
			if end := <-ended; !errors.Is(end, net.ErrClosed) {
				err = errors.Join(err, end)
			}
			return err
		}
		select {
		case err := <-ended:
			return err
		case <-time.After(barrierPoll):
		}
	}
}
