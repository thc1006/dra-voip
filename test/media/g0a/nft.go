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

package g0a

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// NftHelperImage runs nftclock, which is mounted, not built in.
const NftHelperImage = "localhost/dra-voip/nft-helper:0.1"

// nftTimeout bounds each reply of nftclock, the first with its start.
var nftTimeout = 30 * time.Second

// nftPrep makes the table and chain the injected rules go to.
var nftPrep = []string{"add table inet dravoip", "add chain inet dravoip in { type filter hook input priority 0; }"}

// NFT is nftclock in the nft-helper container in relay-1's network
// namespace, with nft -e -i running for the whole call.
type NFT struct {
	in     io.WriteCloser
	lines  chan string // nftclock's stdout, closed at its end
	wait   func() error
	cancel context.CancelFunc
	stderr *bytes.Buffer
	broken error // set once a reply is lost
}

// nftSpec runs nftclock, at host path bin, in relay-1's network namespace.
func nftSpec(t topology.Topology, labels map[string]string, bin string) containers.Spec {
	return containers.Spec{Name: containerName(t, "nft-helper"), Image: NftHelperImage, Labels: labels,
		NetnsOf: containerName(t, t.Relays[0].Name), CapAdd: []string{"NET_ADMIN"},
		Mounts: []containers.Mount{{Host: bin, Container: "/usr/local/bin/nftclock", ReadOnly: true}},
		Args:   []string{"nftclock"}}
}

// StartNFT runs s attached and makes the table and chain. On an error
// after the start it returns the NFT too, for the caller to close.
func StartNFT(ctx context.Context, rt *containers.Runtime, s containers.Spec) (*NFT, error) {
	ctx, cancel := context.WithCancel(ctx)
	var stderr bytes.Buffer
	in, out, wait, err := rt.RunAttached(ctx, s, &stderr)
	if err != nil {
		cancel()
		return nil, err
	}
	n := &NFT{in: in, lines: make(chan string, 64), wait: wait, cancel: cancel, stderr: &stderr}
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			n.lines <- sc.Text()
		}
		close(n.lines)
	}()
	for _, c := range nftPrep {
		if _, err := n.do("prep " + c); err != nil {
			return n, err
		}
	}
	return n, nil
}

// do sends cmd and returns the lines of its reply, the last of them ok,
// end, inject or error; an error line is an error too.
func (n *NFT) do(cmd string) ([]string, error) {
	if n.broken != nil {
		return nil, n.broken
	}
	if _, err := io.WriteString(n.in, cmd+"\n"); err != nil {
		n.broken = fmt.Errorf("nftclock: %w", err)
		return nil, n.broken
	}
	timer := time.NewTimer(nftTimeout)
	defer timer.Stop()
	var reply []string
	for {
		select {
		case l, ok := <-n.lines:
			if !ok {
				n.broken = errors.New("nftclock ended")
				return reply, n.broken
			}
			reply = append(reply, l)
			switch {
			case l == "ok" || l == "end" || strings.HasPrefix(l, "inject "):
				return reply, nil
			case strings.HasPrefix(l, "error "):
				return reply, fmt.Errorf("nftclock: %s", l)
			}
		case <-timer.C:
			n.broken = fmt.Errorf("no reply from nftclock to %q in %v", cmd, nftTimeout)
			return reply, n.broken
		}
	}
}

// Close closes nftclock's stdin, which ends it and its container, and
// waits for that, killing it after nftTimeout. It returns what the
// container wrote to stderr.
func (n *NFT) Close() (string, error) {
	_ = n.in.Close()
	kill := time.AfterFunc(nftTimeout, n.cancel)
	defer kill.Stop()
	for range n.lines {
	}
	err := n.wait()
	n.cancel()
	return n.stderr.String(), err
}
