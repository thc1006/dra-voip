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

package executor

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

// A relay that misses silentRounds rounds in a row is silent. A round sends
// it up to pingTries pings and waits pingWait for the answer to each.
const (
	silentRounds = 3
	pingTries    = 3
	pingWait     = 200 * time.Millisecond
)

// heard is what the rounds found of a relay: whether it ever answered, and
// how many it missed in a row since.
type heard struct {
	answered bool
	missed   int
}

func (h heard) silent() bool { return h.missed >= silentRounds }

func (h heard) answers() bool { return h.answered && !h.silent() }

// Ping runs a round: it pings at once the members of all sets that the
// record makes available, and forgets the others. A silent relay that
// answers ends the wait of its member.
func (e *Executor) Ping(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, err := e.load()
	if err != nil {
		return err
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	relays := map[string]heard{}
	for id := range r.Sets {
		url := applied(r, id).Member
		if !available(r, id, url) {
			continue
		}
		wg.Go(func() {
			err := e.ping(ctx, url)
			mu.Lock()
			defer mu.Unlock()
			h := e.relays[url]
			if err != nil {
				h.missed++
				relays[url] = h
				return
			}
			if h.silent() {
				delete(e.retries, Row{SetID: id, URL: url})
			}
			relays[url] = heard{answered: true}
		})
	}
	wg.Wait()
	e.relays = relays
	return nil
}

// pingUDP sends member, udp:IPV4:PORT, the ng protocol's ping as Kamailio
// does, and fails if no pong comes.
func pingUDP(ctx context.Context, member string) error {
	conn, err := (&net.Dialer{}).DialContext(ctx, "udp4", strings.TrimPrefix(member, "udp:"))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	cookie, buf := rand.Text(), make([]byte, 1500)
	for range pingTries {
		if err = conn.SetReadDeadline(time.Now().Add(pingWait)); err != nil {
			return err
		}
		if _, err = conn.Write([]byte(cookie + " d7:command4:pinge")); err != nil {
			return err
		}
		for err == nil {
			var n int
			if n, err = conn.Read(buf); err == nil && string(buf[:n]) == cookie+" d6:result4:ponge" {
				return nil
			}
		}
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			break
		}
	}
	return fmt.Errorf("%s does not answer a ping: %w", member, err)
}
