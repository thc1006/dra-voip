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

// Command pidwatch reports when a process exits, as an interval on
// CLOCK_REALTIME.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
)

const usage = `usage: pidwatch -pid PID [-timeout 10m] [-polls FILE] -- ARGV...

pidwatch opens a pidfd for PID and polls it every millisecond, reading
CLOCK_REALTIME right before and right after each poll. Once a poll found
the process running it prints "watching PID". When the process exits it prints
"exited BEFORE AFTER", in nanoseconds since the epoch: the read before the
last poll that found the process running and the read after the poll that
found it gone. At the timeout, or on SIGINT or SIGTERM, it prints
"running BEFORE" instead. The process's command line must be ARGV, and
its start time in /proc must be the same before and after the pidfd is
opened, so that the pidfd is that process's and not one that got the pid
later. With -polls, it then writes each poll to FILE as "BEFORE AFTER
running" or "BEFORE AFTER exited". Exit status: 0 after either line, 1 when the check or
the watch fails, 2 for a usage error.`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("pidwatch", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	pid := f.Int("pid", 0, "")
	timeout := f.Duration("timeout", 10*time.Minute, "")
	polls := f.String("polls", "", "")
	err := f.Parse(args)
	switch {
	case err != nil:
	case *pid <= 1:
		err = fmt.Errorf("pid %d", *pid)
	case *timeout <= 0:
		err = fmt.Errorf("timeout %v", *timeout)
	case f.NArg() == 0 || args[len(args)-f.NArg()-1] != "--":
		err = fmt.Errorf("want -- and the command line of the process, got %q", f.Args())
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "pidwatch: %v\n%s\n", err, usage)
		return 2
	}
	if err := watchPID(ctx, *pid, f.Args(), *timeout, *polls, stdout); err != nil {
		_, _ = fmt.Fprintf(stderr, "pidwatch: %v\n", err)
		return 1
	}
	return 0
}
