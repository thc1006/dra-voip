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
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/publish"
)

// probeTimeout bounds the probe's request to /readyz.
const probeTimeout = 2 * time.Second

// readyzURL is the node's /readyz; a seam for tests.
var readyzURL = "http://" + publish.ReadyzAddr.String() + "/readyz"

// probe is the readiness probe of a dra-voip-node that may wait for
// another one's lock: it passes while the node waits after its self
// check, and while it holds the lock and /readyz answers 200 in the name
// of its own Pod. It returns 0 when ready, 1 when not and 2 for a usage
// error.
func probe(args []string, stderr io.Writer) int {
	f := flag.NewFlagSet("dra-voip-node probe", flag.ContinueOnError)
	f.SetOutput(stderr)
	file := f.String("phase-file", "", "the file the node writes its phase to (required)")
	pod := f.String("pod-uid", os.Getenv("POD_UID"), "the UID of this Pod (default $POD_UID)")
	if err := f.Parse(args); err != nil {
		return 2
	}
	if *file == "" || *pod == "" || f.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, "dra-voip-node probe: needs --phase-file and a Pod UID, and no arguments")
		return 2
	}
	if err := ready(*file, *pod); err != nil {
		_, _ = fmt.Fprintf(stderr, "dra-voip-node probe: %v\n", err)
		return 1
	}
	return 0
}

// ready returns why the node of pod, which writes its phase to file, is
// not ready, or nil.
func ready(file, pod string) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	switch phase := strings.TrimSpace(string(b)); phase {
	case "waiting":
		return nil
	case "holding":
	default:
		return fmt.Errorf("phase %q", phase)
	}
	c := http.Client{Timeout: probeTimeout}
	resp, err := c.Get(readyzURL)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if got := resp.Header.Get(publish.PodHeader); got != pod {
		return fmt.Errorf("/readyz answered for Pod %q", got)
	}
	if resp.StatusCode != http.StatusOK {
		return errors.New("/readyz: " + resp.Status)
	}
	return nil
}
