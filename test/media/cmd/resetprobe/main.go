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

// Command resetprobe finds out whether a lab node's audit log gets the
// records of nftables resets; see usage.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/thc1006/dra-voip/test/media/faults"
)

const usage = `usage: resetprobe [-nft PATH] [-dry-run]

resetprobe makes table inet dravoip_probe with nft, resets its counters
the three ways that zero a counter and keep its handle, deletes the
table, and prints as JSON whether audit is on and which of the kernel's
records of the table the audit log group got: nft_reset_obj,
nft_reset_rule and nft_reset_setelem. Run it as root on a lab node.
With -dry-run it prints the nft steps and changes nothing. SIGINT,
SIGTERM or SIGHUP end the probe, and the table is still deleted.
Exit status: 0 when the probe ran, whatever it found, 1 when it failed,
2 for a usage error.`

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

// probeResets is a seam for tests.
var probeResets = faults.ProbeResets

func run(args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("resetprobe", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	nft := f.String("nft", "nft", "")
	dry := f.Bool("dry-run", false, "")
	if err := f.Parse(args); err != nil || f.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	if *dry {
		if err := faults.PrintProbe(stdout, *nft); err != nil {
			_, _ = fmt.Fprintf(stderr, "resetprobe: %v\n", err)
			return 1
		}
		return 0
	}
	// A signal cancels the probe's steps; the table is deleted after it.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	r, err := probeResets(ctx, *nft)
	if err == nil {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		err = enc.Encode(r)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "resetprobe: %v\n", err)
		return 1
	}
	return 0
}
