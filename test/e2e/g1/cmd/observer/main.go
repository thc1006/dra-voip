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

// Command observer records, from early in a boot, the inotify events of
// the directories that D11-G1 orders: the CDI spec directory and the
// kubelet's plugin registry.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

const usage = `usage: observer [-record FILE] DIR...

observer makes each DIR that is not there, root's with mode 0755, and
records that it did, then watches every DIR with one inotify instance.
Once all watches are in place it records "ready" and, when NOTIFY_SOCKET
is set, sends systemd READY=1. Each inotify event after that is a line
of the record, in the order the kernel queued it; a created or moved-in
entry carries its inode and file type. The lines are dra-voip-node's
event lines, numbered from 1 in this process, appended to FILE
(default /var/lib/dra-voip-observer/record). It runs until SIGTERM, and
records "stop" then. Exit status: 0 after SIGTERM, 1 when the watch
fails, 2 for a usage error.`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stderr io.Writer) int {
	f := flag.NewFlagSet("observer", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	record := f.String("record", "/var/lib/dra-voip-observer/record", "")
	if err := f.Parse(args); err != nil || f.NArg() == 0 {
		_, _ = fmt.Fprintf(stderr, "observer: %v\n%s\n", err, usage)
		return 2
	}
	if err := observeTo(ctx, *record, f.Args()); err != nil {
		_, _ = fmt.Fprintf(stderr, "observer: %v\n", err)
		return 1
	}
	return 0
}
