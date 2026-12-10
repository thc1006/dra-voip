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

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"regexp"
	"time"
)

// runID keeps a run ID one word of the marker.
var runID = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func mark(_ context.Context, args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("mark", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	to, run, when, from := f.String("to", "", ""), f.String("run", "", ""), f.String("when", "", ""), f.String("from", "", "")
	err := f.Parse(args)
	var dst netip.AddrPort
	switch {
	case err != nil:
	case !runID.MatchString(*run):
		err = fmt.Errorf("run ID %q", *run)
	case *when != "before" && *when != "after":
		err = fmt.Errorf("-when %q, want before or after", *when)
	case f.NArg() > 0:
		err = fmt.Errorf("unexpected %q", f.Args())
	default:
		dst, err = netip.ParseAddrPort(*to)
	}
	var src netip.Addr
	if err == nil && *from != "" {
		src, err = netip.ParseAddr(*from)
	}
	if err != nil {
		return usageError(stderr, err)
	}
	c, err := net.DialUDP("udp", laddr(src), net.UDPAddrFromAddrPort(dst))
	if err != nil {
		return failed(stderr, err)
	}
	defer func() { _ = c.Close() }()
	payload := fmt.Sprintf("DRAVOIP-MARK v1 %s %s", *run, *when)
	before := time.Now()
	_, err = c.Write([]byte(payload))
	after := time.Now()
	if err == nil {
		_, err = fmt.Fprintf(stdout, "mark %s %d %d\n", *when, before.UnixNano(), after.UnixNano())
	}
	if err != nil {
		return failed(stderr, err)
	}
	return 0
}
