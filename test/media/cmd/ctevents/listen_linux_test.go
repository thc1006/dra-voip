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
	"encoding/binary"
	"errors"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// netlinkMsg is a netlink message of type typ with payload b.
func netlinkMsg(typ uint16, b []byte) []byte {
	h := binary.NativeEndian.AppendUint32(nil, uint32(16+len(b)))
	h = binary.NativeEndian.AppendUint16(h, typ)
	h = append(h, make([]byte, 10)...) // flags, sequence and port
	return append(h, b...)
}

func TestRead(t *testing.T) {
	stop := errors.New("socket closed")
	steps := []struct {
		b   []byte
		err error
	}{
		{err: unix.ENOBUFS},
		{b: slices.Concat(netlinkMsg(subsysCT<<8|msgNew, message(protoUDP)), netlinkMsg(subsysCT<<8|1, message(protoUDP)))},
		{err: stop},
	}
	recv := func(b []byte) (int, error) {
		s := steps[0]
		steps = steps[1:]
		return copy(b, s.b), s.err
	}
	var out bytes.Buffer
	if err := read(&out, recv); !errors.Is(err, stop) {
		t.Errorf("read = %v, want %v", err, stop)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || lines[0] != "lost events: the socket buffer was full" || !strings.Contains(lines[1], " event=NEW id=3735928559 ") {
		t.Errorf("read wrote %q, want the lost events line and one NEW event", lines)
	}
}
