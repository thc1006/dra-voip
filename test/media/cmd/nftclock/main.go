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

// Command nftclock times nft rule loads next to nft; see usage.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

const usage = `usage: nftclock [-timeout D] [-nft PATH] [-a] < COMMANDS
       nftclock -netlink < COMMANDS

nftclock runs nft -e -i as its child and reads commands, one per line:

  prep CMD        load CMD; reply ok
  inject ID CMD   read the clock (E_min), load CMD and read it again on
                  nft's "# new generation" (E_max); reply
                  "inject ID E_MIN E_MAX" in Unix nanoseconds
  list CMD        reply with nft's stdout as it is, then end; CMD must list
                  one block, as a table or chain, which ends with its brace

A load must add to the ruleset or replace in it: nft prints no generation
line otherwise, not even for a delete, so replace a rule to end it.
nft's echo of a load comes first as "echo TAG LINE", with the handle
under -a, and its stderr as "detail TAG LINE"; a failed command ends its
reply with "error TAG MESSAGE". TAG is the inject's ID, or the command's
name. After a timeout every command fails with "session broken", as a
late generation line could answer the next one. At EOF nftclock closes
nft's stdin, waits for it and exits 0, or 1 if the session broke.

With -netlink nftclock runs no nft. It takes prep and inject of the
rules the lab injects into chain pre of table bridge dravoip_lab, sends
each as one netlink batch, reads E_max once the kernel has committed it,
and echoes the rule's handle. list takes only list table bridge dravoip_lab
and answers with each rule's handle, counter and comment. Any other
command is an error.`

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }

// line is a line of nft's output and when it was read.
type line struct {
	text   string
	stderr bool
	at     time.Time
	eof    bool
}

type session struct {
	in      io.WriteCloser // nft's stdin
	lines   chan line
	out     io.Writer
	timeout time.Duration
	broken  bool
	eofs    int // of nft's two pipes, how many have ended
}

// marker is the last of nft's error lines, under the bad part.
var marker = regexp.MustCompile(`^[ ~^]*[~^][ ~^]*$`)

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("nftclock", flag.ContinueOnError)
	f.SetOutput(stderr)
	timeout := f.Duration("timeout", time.Second, "how long nft gets for a command")
	nftPath := f.String("nft", "nft", "the nft binary")
	handles := f.Bool("a", false, "have nft echo each object's handle, as nft -a does")
	netlink := f.Bool("netlink", false, "load the lab's injections through netlink, without nft")
	if err := f.Parse(args); err != nil || f.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	if *netlink {
		return runNetlink(stdin, stdout, stderr)
	}
	nftArgs := []string{"-e", "-i"}
	if *handles {
		nftArgs = append([]string{"-a"}, nftArgs...)
	}
	cmd := exec.Command(*nftPath, nftArgs...)
	in, err := cmd.StdinPipe()
	var outPipe, errPipe io.ReadCloser
	if err == nil {
		outPipe, err = cmd.StdoutPipe()
	}
	if err == nil {
		errPipe, err = cmd.StderrPipe()
	}
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "nftclock: %v\n", err)
		return 1
	}
	s := &session{in: in, lines: make(chan line, 64), out: stdout, timeout: *timeout}
	go s.read(outPipe, false)
	go s.read(errPipe, true)
	cmds := bufio.NewScanner(stdin)
	for cmds.Scan() {
		if c := strings.TrimSpace(cmds.Text()); c != "" {
			s.do(c)
		}
	}
	return s.close(cmd, stderr)
}

// read sends each line of r, then EOF, to s.lines.
func (s *session) read(r io.Reader, stderr bool) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		s.lines <- line{text: sc.Text(), stderr: stderr, at: time.Now()}
	}
	s.lines <- line{stderr: stderr, eof: true}
}

func (s *session) reply(kind, tag, text string) {
	_, _ = fmt.Fprintf(s.out, "%s %s %s\n", kind, tag, text)
}

// do runs one command and writes its reply.
func (s *session) do(c string) {
	verb, rest, _ := strings.Cut(c, " ")
	tag := verb
	if verb == "inject" {
		tag, rest, _ = strings.Cut(rest, " ")
	}
	switch {
	case verb != "prep" && verb != "inject" && verb != "list":
		s.reply("error", verb, "unknown command")
		return
	case tag == "" || rest == "":
		s.reply("error", verb, "missing ID or nft command")
		return
	case s.broken || s.stray():
		s.reply("error", tag, "session broken")
		return
	}
	eMin := time.Now()
	if _, err := io.WriteString(s.in, rest+"\n"); err != nil {
		s.broken = true
		s.reply("error", tag, err.Error())
		return
	}
	eMax, msg := s.await(tag, verb == "list")
	switch {
	case msg != "":
		s.reply("error", tag, msg)
	case verb == "prep":
		_, _ = fmt.Fprintln(s.out, "ok")
	case verb == "list":
		_, _ = fmt.Fprintln(s.out, "end")
	default:
		s.reply("inject", tag, fmt.Sprintf("%d %d", eMin.UnixNano(), eMax.UnixNano()))
	}
}

// stray reports, and breaks the session on, output that came while no
// command waited: it belongs to none.
func (s *session) stray() bool {
	select {
	case l := <-s.lines:
		if l.eof {
			s.eofs++
		}
		s.broken = true
		return true
	default:
		return false
	}
}

// await waits for nft's answer to a load, the time of its generation
// line, or with list to the end of a listing; or for an error message.
func (s *session) await(tag string, list bool) (time.Time, string) {
	timer := time.NewTimer(s.timeout)
	defer timer.Stop()
	var nftErr string
	depth, opened := 0, false
	for {
		select {
		case <-timer.C:
			if nftErr != "" {
				return time.Time{}, nftErr
			}
			s.broken = true
			return time.Time{}, "timeout"
		case l := <-s.lines:
			switch {
			case l.eof:
				s.eofs++
				s.broken = true
				if nftErr != "" {
					return time.Time{}, nftErr
				}
				return time.Time{}, "nft exited"
			case l.stderr:
				s.reply("detail", tag, l.text)
				if nftErr == "" && strings.HasPrefix(l.text, "Error:") {
					nftErr = l.text
				}
				if nftErr != "" && marker.MatchString(l.text) {
					return time.Time{}, nftErr
				}
			case list:
				_, _ = fmt.Fprintln(s.out, l.text)
				depth += strings.Count(l.text, "{") - strings.Count(l.text, "}")
				opened = opened || strings.Contains(l.text, "{")
				if opened && depth <= 0 {
					return l.at, ""
				}
			case strings.HasPrefix(l.text, "# new generation"):
				return l.at, ""
			default:
				s.reply("echo", tag, l.text)
			}
		}
	}
}

// close ends nft once its stdin is closed, killing it after the timeout.
func (s *session) close(cmd *exec.Cmd, stderr io.Writer) int {
	_ = s.in.Close()
	timer := time.NewTimer(s.timeout)
	defer timer.Stop()
	for s.eofs < 2 {
		select {
		case l := <-s.lines:
			if l.eof {
				s.eofs++
			}
		case <-timer.C:
			_ = cmd.Process.Kill()
			s.broken = true
			timer.Reset(s.timeout)
		}
	}
	if err := cmd.Wait(); err != nil && !s.broken {
		_, _ = fmt.Fprintf(stderr, "nftclock: nft: %v\n", err)
		return 1
	}
	if s.broken {
		return 1
	}
	return 0
}
