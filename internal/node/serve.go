//go:build linux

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

package node

import (
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/internal/authority"
)

var chownSocket = os.Chown

// serve serves the socket in uid's config directory, unless it does.
func (n *Node) serve(uid string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.servers[uid] != nil {
		return nil
	}
	s, err := authority.Listen(filepath.Join(n.Claims, uid), claimSocket{n, uid}, chownSocket)
	if err != nil {
		return err
	}
	if n.servers == nil {
		n.servers = map[string]*authority.Server{}
	}
	n.servers[uid] = s
	return nil
}

// stopServingAll closes every claim's socket and waits for the requests
// of every socket closed so far.
func (n *Node) stopServingAll() {
	n.mu.Lock()
	uids := slices.Collect(maps.Keys(n.servers))
	n.mu.Unlock()
	for _, uid := range uids {
		n.stopServing(uid)
	}
	n.closed.Wait()
}

// stopServing closes uid's socket before its config directory goes. Its
// requests in flight may wait on the API and are not waited for: once
// the claim is revoked they cannot commit.
func (n *Node) stopServing(uid string) {
	n.mu.Lock()
	s := n.servers[uid]
	delete(n.servers, uid)
	n.mu.Unlock()
	if s == nil {
		return
	}
	_ = s.Close()
	n.closed.Go(s.Wait)
}
