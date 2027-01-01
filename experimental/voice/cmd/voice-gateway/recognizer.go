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
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/experimental/voice/gateway"
)

// answer is what the program printed. A write past the longest valid answer
// fails, which closes the pipe.
type answer []byte

func (a *answer) Write(p []byte) (int, error) {
	if len(*a)+len(p) > len("reject\n") {
		return 0, errors.New("the recognizer printed too much")
	}
	*a = append(*a, p...)
	return len(p), nil
}

// killGroup kills the process group of a command. os/exec wants to hear if it
// ended already, else its result would be lost.
func killGroup(pid int) error {
	err := syscall.Kill(-pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

// recognizer runs the program for each command. It gets little-endian PCM16 on
// its input, prints hello or reject, and sees no environment but PATH. It is
// killed with its process group when ctx ends.
func recognizer(program string) gateway.Recognizer {
	return func(ctx context.Context, pcm []int16) (bool, error) {
		in, err := binary.Append(nil, binary.LittleEndian, pcm)
		if err != nil {
			return false, err
		}
		cmd := exec.CommandContext(ctx, program)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
		var out answer
		cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(in), &out, os.Stderr
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return killGroup(cmd.Process.Pid) }
		cmd.WaitDelay = 100 * time.Millisecond // for a child that keeps the output open
		if err := cmd.Run(); err != nil {
			return false, err
		}
		switch string(out) {
		case "hello\n":
			return true, nil
		case "reject\n":
			return false, nil
		}
		return false, fmt.Errorf("%s printed %q, want hello or reject", program, out)
	}
}
