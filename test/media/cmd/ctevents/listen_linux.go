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
	"fmt"
	"io"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// listen joins ctnetlink's NEW and DESTROY groups, writes "listening"
// and then reads the events as read does.
func listen(w io.Writer) error {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_NETFILTER)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	groups := uint32(1<<(groupNew-1) | 1<<(groupDestroy-1))
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: groups}); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(w, "listening"); err != nil {
		return err
	}
	return read(w, func(b []byte) (int, error) {
		n, _, err := unix.Recvfrom(fd, b, 0)
		return n, err
	})
}

// read writes a line for each event recv returns, until it fails. A full
// socket buffer loses events, which a line says.
func read(w io.Writer, recv func([]byte) (int, error)) error {
	buf := make([]byte, 1<<16)
	for {
		n, err := recv(buf)
		if errors.Is(err, unix.ENOBUFS) {
			if _, err := fmt.Fprintln(w, "lost events: the socket buffer was full"); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		at := time.Now()
		msgs, err := syscall.ParseNetlinkMessage(buf[:n])
		if err != nil {
			return err
		}
		for _, m := range msgs {
			if l, ok := event(at, m.Header.Type, m.Data); ok {
				if _, err := fmt.Fprintln(w, l); err != nil {
					return err
				}
			}
		}
	}
}
