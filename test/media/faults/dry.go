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

package faults

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// DryRun runs steps as the lab would, through the lab table's checks,
// against an nftclock that loads nothing, on a clock that does not wait,
// and counts the drops still held at the end. It writes each nft command
// to log, after its time from the start, and the readings to
// dir/injections.
func DryRun(ctx context.Context, dir string, steps []Step, log io.Writer) ([]runjson.Injection, error) {
	start := time.Unix(0, 0).UTC()
	var at time.Duration
	n, err := g0a.AttachNFT(ctx, dryNftclock(log, func() time.Duration { return at }), g0b.LabTable, dir)
	if err != nil {
		return nil, err
	}
	r := Runner{Inj: n, Now: func() time.Time { return start.Add(at) }, Sleep: func(ctx context.Context, d time.Duration) error {
		at += max(d, 0)
		return ctx.Err()
	}}
	ins, err := r.Run(ctx, start, steps)
	err = errors.Join(err, Count(n, ins))
	_, cerr := n.Close()
	return ins, errors.Join(err, cerr)
}

var (
	handleIn  = regexp.MustCompile(`^replace rule \S+ \S+ \S+ handle ([0-9]+) `)
	commentIn = regexp.MustCompile(`comment "(dravoip:[a-z0-9-]+)"$`)
)

// dryNftclock answers as nftclock -netlink does and loads nothing: an
// added rule gets the next handle, an inject the time since the start,
// and a list each rule with a zero counter.
func dryNftclock(log io.Writer, since func() time.Duration) g0a.NFTStart {
	return func(ctx context.Context, stderr io.Writer) (io.WriteCloser, io.ReadCloser, func() error, error) {
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		done := make(chan error, 1)
		go func() {
			var rules []string // the comment of handle i+1
			sc := bufio.NewScanner(inR)
			for sc.Scan() {
				_, _ = fmt.Fprintf(log, "+%v %s\n", since(), sc.Text())
				verb, rest, _ := strings.Cut(sc.Text(), " ")
				tag := verb
				if verb == "inject" {
					tag, rest, _ = strings.Cut(rest, " ")
				}
				var reply []string
				switch c := commentIn.FindStringSubmatch(rest); {
				case verb == "list":
					for i, c := range rules {
						reply = append(reply, fmt.Sprintf("rule handle %d counter packets 0 bytes 0 comment %q", i+1, c))
					}
					reply = append(reply, "end")
				case c == nil:
					reply = []string{"error " + tag + " not a lab injection"}
				default:
					h := len(rules) + 1
					if m := handleIn.FindStringSubmatch(rest); m != nil {
						h, _ = strconv.Atoi(m[1])
					} else {
						rules = append(rules, c[1])
					}
					reply = []string{fmt.Sprintf("echo %s %s # handle %d", tag, rest, h), "ok"}
					if verb == "inject" {
						ns := int64(since())
						reply[1] = fmt.Sprintf("inject %s %d %d", tag, ns, ns)
					}
				}
				if _, err := io.WriteString(outW, strings.Join(reply, "\n")+"\n"); err != nil {
					break
				}
			}
			done <- errors.Join(sc.Err(), outW.Close())
		}()
		return inW, outR, func() error { return <-done }, nil
	}
}
