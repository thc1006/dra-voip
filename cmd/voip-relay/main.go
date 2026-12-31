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

// Command voip-relay runs in a relay Pod: it holds the block's gate and an
// epoch from dra-voip-node. The init container installs it into the Pod,
// and the readiness probe asks the running relay.
package main

import (
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/relay"
)

const usage = `usage: voip-relay run [--demo-media] [--protocol=1|2] [--termination-grace-period=SECONDS]
                       [--accept-rtpengine-version=VERSION]
       voip-relay install DST
       voip-relay probe

--demo-media starts RTPengine and the NG gate without ConfirmStart, for
demos and tests only, with protocol 1. --protocol is the version of every
message to dra-voip-node, 1 by default. --termination-grace-period is the
Pod's: under protocol 2, SIGTERM then drains the relay until 30 s before
it ends, and with 30 s or less, or 0, the default, SIGTERM ends it.
RTPengine must be mr13.4.1.1 or later, for CVE-2025-53399, unless its
version is --accept-rtpengine-version.`

func main() { os.Exit(run(os.Args[1:], os.Stderr)) }

// Seams for tests: where probe asks and where run leaves its termination
// message.
var (
	readySocket    = relay.ReadySocket
	terminationLog = "/dev/termination-log"
)

// run returns 2 for a usage error and 1 when the subcommand fails.
func run(args []string, stderr io.Writer) int {
	var err error
	switch {
	case len(args) > 0 && args[0] == "run":
		f := flag.NewFlagSet("run", flag.ContinueOnError)
		f.SetOutput(io.Discard)
		demoMedia := f.Bool("demo-media", false, "")
		protocol := f.Int("protocol", 1, "")
		grace := f.Int("termination-grace-period", 0, "")
		accept := f.String("accept-rtpengine-version", "", "")
		// Demo media runs RTPengine without ConfirmStart, which protocol 2 needs.
		if f.Parse(args[1:]) != nil || f.NArg() > 0 || *protocol != 1 && *protocol != 2 || *protocol == 2 && *demoMedia || *grace < 0 {
			_, _ = fmt.Fprintln(stderr, usage)
			return 2
		}
		err = runRelay(*demoMedia, *protocol, time.Duration(*grace)*time.Second, *accept, slog.New(slog.NewTextHandler(stderr, nil)))
		// Kubernetes shows the termination message in the Pod's status.
		var msg []string
		if *demoMedia {
			msg = append(msg, "demo media mode, without ConfirmStart")
		}
		if err != nil {
			msg = append(msg, err.Error())
		}
		if len(msg) > 0 {
			_ = os.WriteFile(terminationLog, []byte(strings.Join(msg, ": ")), 0o644)
		}
	case len(args) == 2 && args[0] == "install":
		err = relay.Install(args[1])
	case len(args) == 1 && args[0] == "probe":
		err = relay.Probe(readySocket)
	default:
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "voip-relay %s: %v\n", args[0], err)
		return 1
	}
	return 0
}
