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

// Command ngquery asks an RTPengine relay about a call over the NG
// protocol and writes the reply as it came.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"
)

const usage = `usage: ngquery -ng IP:PORT -call-id ID [-key NAME=VALUE]... [-timeout 1s]

ngquery sends an NG query for the call to the relay's NG port over UDP
and writes the bencoded dictionary of the reply to stdout, byte for byte,
without the cookie. Each -key adds a string to the query, as the from-tag
and the dra-* keys a relay's gate asks for. It sends the request up to three times with the same
cookie, waiting the timeout for each, and ignores replies with another
cookie. Exit status: 0 with a reply, 1 without one, 2 for a usage error.`

// tries is how often the request is sent; a relay answers a repeated
// cookie from its cache.
const tries = 3

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("ngquery", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	ng := f.String("ng", "", "")
	callID := f.String("call-id", "", "")
	timeout := f.Duration("timeout", time.Second, "")
	keys := map[string]string{}
	f.Func("key", "", func(kv string) error {
		k, v, ok := strings.Cut(kv, "=")
		if _, dup := keys[k]; !ok || k == "" || k == "call-id" || k == "command" || dup {
			return fmt.Errorf("key %q", kv)
		}
		keys[k] = v
		return nil
	})
	err := f.Parse(args)
	var addr netip.AddrPort
	switch {
	case err != nil:
	case *callID == "":
		err = errors.New("no -call-id")
	case *timeout <= 0:
		err = fmt.Errorf("timeout %v", *timeout)
	case f.NArg() > 0:
		err = fmt.Errorf("unexpected %q", f.Args())
	default:
		addr, err = netip.ParseAddrPort(*ng)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "ngquery: %v\n%s\n", err, usage)
		return 2
	}
	keys["call-id"], keys["command"] = *callID, "query"
	reply, err := query(ctx, addr, keys, *timeout)
	if err == nil {
		_, err = stdout.Write(reply)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "ngquery: %v\n", err)
		return 1
	}
	return 0
}

// query sends the query of keys and returns the reply after its cookie.
func query(ctx context.Context, addr netip.AddrPort, keys map[string]string, timeout time.Duration) ([]byte, error) {
	c, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(addr))
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = c.SetReadDeadline(time.Now()) })
	defer stop()
	b := make([]byte, 6)
	_, _ = rand.Read(b) // never fails
	cookie := []byte(hex.EncodeToString(b) + " ")
	// Keys in sorted order, as bencode requires.
	req := append(cookie, 'd')
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		req = fmt.Appendf(req, "%d:%s%d:%s", len(k), k, len(keys[k]), keys[k])
	}
	req = append(req, 'e')
	buf := make([]byte, 65536)
	for range tries {
		if _, err := c.Write(req); err != nil {
			return nil, err
		}
		if err := c.SetReadDeadline(time.Now().Add(timeout)); err != nil {
			return nil, err
		}
		for {
			n, err := c.Read(buf)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, os.ErrDeadlineExceeded) {
				break
			}
			if err != nil {
				return nil, err
			}
			if reply, ok := bytes.CutPrefix(buf[:n], cookie); ok {
				return bytes.Clone(reply), nil
			}
		}
	}
	return nil, fmt.Errorf("no reply from %v after %d tries of %v", addr, tries, timeout)
}
