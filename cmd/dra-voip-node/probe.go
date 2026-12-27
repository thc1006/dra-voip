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
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/thc1006/dra-voip/internal/publish"
)

// readyzURL is the node's /readyz; a seam for tests.
var readyzURL = "http://" + publish.ReadyzAddr.String() + "/readyz"

// probe is the readiness probe of a node with --handover-dir. It returns 0
// if /readyz answers 200 in the name of its own Pod, or the Pod stands by
// after a yield, 1 if not and 2 for a usage error.
func probe(args []string, stderr io.Writer) int {
	f := flag.NewFlagSet("dra-voip-node probe", flag.ContinueOnError)
	f.SetOutput(stderr)
	pod := f.String("pod-uid", os.Getenv("POD_UID"), "the UID of this Pod (default $POD_UID)")
	dir := f.String("handover-dir", "", "the node's --handover-dir")
	if err := f.Parse(args); err != nil {
		return 2
	}
	if *pod == "" || *dir == "" || f.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, "dra-voip-node probe: needs --handover-dir, --pod-uid or $POD_UID, and no arguments")
		return 2
	}
	if standsBy(*dir) {
		return 0
	}
	if err := ready(*pod); err != nil {
		_, _ = fmt.Fprintf(stderr, "dra-voip-node probe: %v\n", err)
		return 1
	}
	return 0
}

// ready returns why the node of pod is not ready, or nil.
func ready(pod string) error {
	c := http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get(readyzURL)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if got := resp.Header.Get(publish.PodHeader); got != pod {
		return fmt.Errorf("/readyz answered for Pod %q", got)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("/readyz: %s", resp.Status)
	}
	return nil
}
