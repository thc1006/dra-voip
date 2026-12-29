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

// Command expansion writes as JSON when the watches of a G3 run got each
// step of adding Relay NAME (g3.Expansion), from the watch files in DIR.
// With -baseline, the relay is one of B01's baseline build.
// With -kubevoip, NAME is a KubeVoIP MediaRelay and the step is adding
// its replica REPLICA. With -media, the media address of the added relay,
// it also gives the probe calls in DIR and when the first of them passed.
// A probe call that could not be judged is marked "unread", its reason
// goes to stderr, and the exit status is 1. With -call, the directory in DIR of the call in
// progress between ua-a and ua-b, it also gives the longest gap in the
// media of each direction from the request to the time in CALL/until. With
// -since, it gives those gaps from TIME on, in RFC 3339, and reads no
// watch.
//
// Usage: expansion [-baseline | -kubevoip REPLICA] [-media IP:START-END] [-call CALL] DIR NAME
//
//	expansion -since TIME -call CALL DIR
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g3"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

const usage = "usage: expansion [-baseline | -kubevoip REPLICA] [-media IP:START-END] [-call CALL] DIR NAME\n       expansion -since TIME -call CALL DIR"

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("expansion", flag.ContinueOnError)
	fs.SetOutput(stderr)
	baseline := fs.Bool("baseline", false, "the relay is one of the baseline build")
	replica := fs.Int("kubevoip", 0, "the KubeVoIP replica added")
	var media *g3.Media
	fs.Func("media", "where the added relay takes media", func(s string) error {
		m, err := g3.ParseMedia(s)
		media = &m
		return err
	})
	call := fs.String("call", "", "the call in progress")
	var since time.Time
	fs.Func("since", "the time from which the call's gaps count", func(s string) (err error) {
		since, err = time.Parse(time.RFC3339Nano, s)
		return err
	})
	err := fs.Parse(args)
	if err == nil && !since.IsZero() && *call != "" && fs.NArg() == 1 && fs.NFlag() == 2 {
		return gaps(filepath.Join(fs.Arg(0), *call), since, stdout, stderr)
	}
	kubevoip := false
	fs.Visit(func(f *flag.Flag) { kubevoip = kubevoip || f.Name == "kubevoip" })
	if err != nil || fs.NArg() != 2 || !since.IsZero() || kubevoip && (*baseline || *replica < 0) {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	var e struct {
		g3.Expansion
		Probes []g3.Probe `json:"probes,omitempty"`
		Gaps   []g3.Gap   `json:"gaps,omitempty"`
	}
	switch {
	case kubevoip:
		e.Expansion, err = g3.ReadKubeVoIPExpansion(fs.Arg(0), fs.Arg(1), *replica)
	case *baseline:
		e.Expansion, err = g3.ReadBaselineExpansion(fs.Arg(0), fs.Arg(1))
	default:
		e.Expansion, err = g3.ReadExpansion(fs.Arg(0), fs.Arg(1))
	}
	var perr, gerr error
	if err == nil && media != nil {
		e.Probes, perr = g3.ReadProbes(fs.Arg(0))
		e.AddProbes(e.Probes, *media)
	}
	if err == nil && *call != "" {
		if e.Accepted.IsZero() {
			gerr = errors.New("no gaps of the call: the watches do not show the request")
		} else {
			e.Gaps, gerr = g3.CallGaps(filepath.Join(fs.Arg(0), *call), e.Accepted)
		}
	}
	if err == nil {
		err = json.NewEncoder(stdout).Encode(e)
	}
	err = errors.Join(err, perr, gerr)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

// gaps writes the gaps of the call in dir from since on.
func gaps(dir string, since time.Time, stdout, stderr io.Writer) int {
	g, err := g3.CallGaps(dir, since)
	err = errors.Join(json.NewEncoder(stdout).Encode(struct {
		Since time.Time `json:"since"`
		Gaps  []g3.Gap  `json:"gaps"`
	}{since, g}), err)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
