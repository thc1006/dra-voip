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
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"golang.org/x/sys/unix"
)

// ProbeResets makes the probe table with nft, resets it the three ways
// that zero a counter in place, and deletes it, also when a reset failed.
// It reports whether audit is on and which records of the table the audit
// log group got. It needs root: CAP_AUDIT_CONTROL to read audit's status
// and CAP_AUDIT_READ for the group.
func ProbeResets(ctx context.Context, nft string) (r ResetReport, err error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_AUDIT)
	if err != nil {
		return ResetReport{}, err
	}
	defer func() { _ = unix.Close(fd) }()
	err = unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: 1 << (unix.AUDIT_NLGRP_READLOG - 1)})
	if err == nil {
		err = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Sec: 1})
	}
	if err == nil {
		r.AuditEnabled, err = auditEnabled(fd)
	}
	if err != nil {
		return ResetReport{}, err
	}
	run := func(ctx context.Context, args []string) error {
		cmd := exec.CommandContext(ctx, nft, args...)
		cmd.Stdin = bytes.NewBufferString(probeScript)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("nft %q: %w: %s", args, err, out)
		}
		return nil
	}
	steps := probeSteps()
	last := len(steps) - 1
	if err := run(ctx, steps[0]); err != nil {
		return r, err
	}
	// The table is deleted also after a failed reset or a canceled ctx.
	defer func() { err = errors.Join(err, run(context.WithoutCancel(ctx), steps[last])) }()
	for _, args := range steps[1:last] {
		if err := run(ctx, args); err != nil {
			return r, err
		}
	}
	var ops []string
	b := make([]byte, 65536)
	for {
		n, _, err := unix.Recvfrom(fd, b, 0)
		if errors.Is(err, unix.EAGAIN) {
			break
		}
		if err != nil {
			return r, err
		}
		ops = auditOps(b[:n], probeTable, ops)
	}
	return report(r.AuditEnabled, ops), nil
}

// auditEnabled asks the kernel for audit's status, struct audit_status,
// whose second field is enabled. Multicast records may come first.
func auditEnabled(fd int) (bool, error) {
	req := make([]byte, 16)
	binary.NativeEndian.PutUint32(req, 16)
	binary.NativeEndian.PutUint16(req[4:], unix.AUDIT_GET)
	binary.NativeEndian.PutUint16(req[6:], unix.NLM_F_REQUEST)
	if err := unix.Sendto(fd, req, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return false, err
	}
	b := make([]byte, 65536)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		n, _, err := unix.Recvfrom(fd, b, 0)
		if err != nil {
			return false, fmt.Errorf("audit status: %w", err)
		}
		switch typ := binary.NativeEndian.Uint16(b[4:]); {
		case n >= 24 && typ == unix.AUDIT_GET:
			return binary.NativeEndian.Uint32(b[20:]) != 0, nil
		case n >= 20 && typ == unix.NLMSG_ERROR && binary.NativeEndian.Uint32(b[16:]) != 0:
			return false, fmt.Errorf("audit status: %w", unix.Errno(-int32(binary.NativeEndian.Uint32(b[16:]))))
		}
	}
	return false, errors.New("audit status: no answer")
}
