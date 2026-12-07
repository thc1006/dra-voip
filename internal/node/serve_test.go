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
	"bufio"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/files"
)

// The socket goes to the relay UID only on a real node.
func init() { chownSocket = func(string, int, int) error { return nil } }

// ask sends AuthorizeStart on uid's socket and returns the reply.
func (tn *testNode) ask(uid string) (authority.Reply, error) {
	// Through the directory's fd, so that a long temp directory does not
	// push the address past 108 bytes.
	d, err := os.Open(filepath.Join(tn.Claims, uid))
	if err != nil {
		return authority.Reply{}, err
	}
	defer func() { _ = d.Close() }()
	c, err := net.Dial("unix", fmt.Sprintf("/proc/self/fd/%d/%s", d.Fd(), files.SocketName))
	if err != nil {
		return authority.Reply{}, err
	}
	defer func() { _ = c.Close() }()
	if _, err := c.Write(authority.EncodeRequest(authority.Request{V: 1, Op: authority.OpAuthorizeStart})); err != nil {
		return authority.Reply{}, err
	}
	line, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil {
		return authority.Reply{}, err
	}
	return authority.DecodeReply(line[:len(line)-1])
}

// A prepared claim's socket answers once Prepare returns, a replay keeps
// it, and Unprepare closes it with the config directory.
func TestPrepareServesSocket(t *testing.T) {
	tn := newTestNode(t)
	for range 2 {
		tn.mustPrepare(t)
		// No gateIngress socket: the reply comes from the claim's handler.
		if r, err := tn.ask(testUID); err != nil || r.Op != authority.OpAuthorizeStart || r.Result != authority.Unavailable {
			t.Fatalf("reply %+v, %v; want Unavailable for AuthorizeStart", r, err)
		}
	}
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	if r, err := tn.ask(testUID); err == nil {
		t.Errorf("reply %+v after Unprepare", r)
	}
	if len(tn.servers) != 0 {
		t.Errorf("servers %v after Unprepare", tn.servers)
	}
}
