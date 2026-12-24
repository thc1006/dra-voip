//go:build rtpengine263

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
	"log/slog"
	"net"
	"time"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/journal"
)

// ServeEpochGate runs the gate of claim and epoch on udp, with a journal at
// path, against RTPengine's TCP NG listener on backend, until either fails.
// It is only for the rtpengine263 tests, which put the gate between
// Kamailio and a real RTPengine; no other build has it.
func ServeEpochGate(udp *net.UDPConn, backend net.Conn, claim, epoch, path string, log *slog.Logger) error {
	id, err := ids.ParseEpochID(epoch)
	if err != nil {
		return err
	}
	j, err := journal.Create(path, 1<<20)
	if err != nil {
		return err
	}
	defer func() { _ = j.Close() }()
	g := newEpochGate(claim, id, ngBackend{backend, bufio.NewReader(backend), log}, j)
	// A busy disk can hold the journal's fsync past 500 ms. 4 s stays
	// below Kamailio's five tries of 1000 ms.
	g.deadline = 4 * time.Second
	return serveNG(udp, log, g.deadline, g.handle)
}
