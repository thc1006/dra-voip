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

// Command nftclock times nft rule loads where the rules go: it runs in the
// nft-helper container, keeps nft -e -i as its child and reads the clock
// next to nft's pipes. It reads commands from stdin, one per line:
//
//	prep CMD        load CMD; reply ok
//	inject ID CMD   read the clock (E_min), load CMD and read it again on
//	                nft's "# new generation" (E_max); reply
//	                "inject ID E_MIN E_MAX" in Unix nanoseconds
//
// nft's echo of a load comes first as "echo TAG LINE" and its stderr as
// "detail TAG LINE"; a failed command ends its reply with "error TAG
// MESSAGE". TAG is the inject's ID, or the command's name. Once nft has
// exited, every later command fails with "session broken". At EOF nftclock
// closes nft's stdin, waits for it and exits 0, or 1 if the session broke.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }

// line is a line of nft's output and when it was read.
type line struct {
	text   string
	stderr bool
	at     time.Time
	eof    bool
}

type session struct {
	in     io.WriteCloser // nft's stdin
	lines  chan line
	out    io.Writer
	broken bool
	eofs   int // of nft's two pipes, how many have ended
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("nftclock", flag.ContinueOnError)
	f.SetOutput(stderr)
	nftPath := f.String("nft", "nft", "the nft binary")
	if err := f.Parse(args); err != nil || f.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, "usage: nftclock [-nft PATH] < COMMANDS")
		return 2
	}
	cmd := exec.Command(*nftPath, "-e", "-i")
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
	s := &session{in: in, lines: make(chan line, 64), out: stdout}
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
	case verb != "prep" && verb != "inject":
		s.reply("error", verb, "unknown command")
		return
	case tag == "" || rest == "":
		s.reply("error", verb, "missing ID or nft command")
		return
	case s.broken:
		s.reply("error", tag, "session broken")
		return
	}
	eMin := time.Now()
	if _, err := io.WriteString(s.in, rest+"\n"); err != nil {
		s.broken = true
		s.reply("error", tag, err.Error())
		return
	}
	eMax, msg := s.await(tag)
	switch {
	case msg != "":
		s.reply("error", tag, msg)
	case verb == "prep":
		_, _ = fmt.Fprintln(s.out, "ok")
	default:
		s.reply("inject", tag, fmt.Sprintf("%d %d", eMin.UnixNano(), eMax.UnixNano()))
	}
}

// await waits for nft's answer to a load: the time of its generation
// line, or an error message.
func (s *session) await(tag string) (time.Time, string) {
	for {
		switch l := <-s.lines; {
		case l.eof:
			s.eofs++
			s.broken = true
			return time.Time{}, "nft exited"
		case l.stderr:
			s.reply("detail", tag, l.text)
		case strings.HasPrefix(l.text, "# new generation"):
			return l.at, ""
		default:
			s.reply("echo", tag, l.text)
		}
	}
}

// close ends nft by closing its stdin.
func (s *session) close(cmd *exec.Cmd, stderr io.Writer) int {
	_ = s.in.Close()
	for s.eofs < 2 {
		if l := <-s.lines; l.eof {
			s.eofs++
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
