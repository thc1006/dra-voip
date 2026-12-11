//go:build linux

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
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/hostcheck"
	"github.com/thc1006/dra-voip/internal/proc"
)

// mask is what observer asks for; IN_IGNORED, IN_Q_OVERFLOW and
// IN_UNMOUNT come without asking.
const mask = unix.IN_CREATE | unix.IN_DELETE | unix.IN_MOVED_FROM | unix.IN_MOVED_TO | unix.IN_DELETE_SELF | unix.IN_MOVE_SELF

var maskNames = []struct {
	bit  uint32
	name string
}{
	{unix.IN_CREATE, "IN_CREATE"}, {unix.IN_DELETE, "IN_DELETE"}, {unix.IN_MOVED_FROM, "IN_MOVED_FROM"},
	{unix.IN_MOVED_TO, "IN_MOVED_TO"}, {unix.IN_DELETE_SELF, "IN_DELETE_SELF"}, {unix.IN_MOVE_SELF, "IN_MOVE_SELF"},
	{unix.IN_UNMOUNT, "IN_UNMOUNT"}, {unix.IN_Q_OVERFLOW, "IN_Q_OVERFLOW"}, {unix.IN_IGNORED, "IN_IGNORED"},
	{unix.IN_ISDIR, "IN_ISDIR"},
}

// entry is the data of an "inotify" line. Ino and Type are what lstat
// found right after the event, for a created or moved-in name.
type entry struct {
	Dir    string   `json:"dir"`
	Name   string   `json:"name,omitempty"`
	Mask   []string `json:"mask"`
	Cookie uint32   `json:"cookie,omitempty"`
	Ino    uint64   `json:"ino,omitempty"`
	Type   string   `json:"type,omitempty"`
}

// observeTo appends the record of dirs to the file record.
func observeTo(ctx context.Context, record string, dirs []string) error {
	if err := os.MkdirAll(filepath.Dir(record), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(record, os.O_WRONLY|os.O_APPEND|os.O_CREATE|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	boot, err := hostcheck.BootID()
	if err != nil {
		return err
	}
	start, err := proc.ReadStartTicks(os.Getpid())
	if err != nil {
		return err
	}
	rec := events.New(f, boot, start, func() (int64, int64) {
		var ts unix.Timespec
		_ = unix.ClockGettime(unix.CLOCK_BOOTTIME, &ts)
		return ts.Nano(), time.Now().UnixNano()
	})
	if err := rec.Record("start", map[string]int{"pid": os.Getpid()}); err != nil {
		return err
	}
	err = observe(ctx, rec, dirs, notify)
	stop := map[string]string{}
	if err != nil {
		stop["error"] = err.Error()
	}
	return errors.Join(err, rec.Record("stop", stop))
}

// observe makes and watches dirs, calls ready once every watch is in
// place, and records each event until ctx ends.
func observe(ctx context.Context, rec *events.Recorder, dirs []string, ready func() error) error {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return err
	}
	in := os.NewFile(uintptr(fd), "inotify")
	defer func() { _ = in.Close() }()
	paths := map[int32]string{}
	for _, d := range dirs {
		if _, err := os.Lstat(d); errors.Is(err, fs.ErrNotExist) {
			// The kubelet makes /var/run/cdi with this mode, later.
			if err := errors.Join(os.MkdirAll(d, 0o755), os.Chmod(d, 0o755)); err != nil {
				return err
			}
			if err := rec.Record("made-dir", map[string]string{"dir": d}); err != nil {
				return err
			}
		}
		wd, err := unix.InotifyAddWatch(fd, d, mask)
		if err != nil {
			return fmt.Errorf("watch %s: %w", d, err)
		}
		var st unix.Stat_t
		if err := unix.Stat(d, &st); err != nil {
			return err
		}
		paths[int32(wd)] = d
		if err := rec.Record("watch", map[string]any{"dir": d, "wd": wd, "dev": st.Dev, "ino": st.Ino}); err != nil {
			return err
		}
	}
	if err := errors.Join(rec.Record("ready", map[string]string{}), ready()); err != nil {
		return err
	}
	defer context.AfterFunc(ctx, func() { _ = in.Close() })()
	buf := make([]byte, 64<<10)
	for {
		n, err := in.Read(buf)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		for b := buf[:n]; len(b) >= unix.SizeofInotifyEvent; {
			wd, m := int32(binary.NativeEndian.Uint32(b)), binary.NativeEndian.Uint32(b[4:])
			l := unix.SizeofInotifyEvent + int(binary.NativeEndian.Uint32(b[12:]))
			e := entry{Dir: paths[wd], Name: strings.TrimRight(string(b[unix.SizeofInotifyEvent:l]), "\x00"),
				Cookie: binary.NativeEndian.Uint32(b[8:])}
			b = b[l:]
			for _, n := range maskNames {
				if m&n.bit != 0 {
					e.Mask = append(e.Mask, n.name)
				}
			}
			if m&(unix.IN_CREATE|unix.IN_MOVED_TO) != 0 {
				e.Ino, e.Type = identify(filepath.Join(e.Dir, e.Name))
			}
			if err := rec.Record("inotify", e); err != nil {
				return err
			}
		}
	}
}

// identify returns the inode and file type of path, or the type "gone"
// once it is.
func identify(path string) (uint64, string) {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return 0, "gone"
	}
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFSOCK:
		return st.Ino, "socket"
	case unix.S_IFREG:
		return st.Ino, "file"
	case unix.S_IFDIR:
		return st.Ino, "dir"
	}
	return st.Ino, "other"
}

// notify sends systemd READY=1 when it started observer as Type=notify.
func notify() error {
	addr := os.Getenv("NOTIFY_SOCKET")
	if addr == "" {
		return nil
	}
	c, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: addr, Net: "unixgram"})
	if err != nil {
		return err
	}
	_, err = c.Write([]byte("READY=1"))
	return errors.Join(err, c.Close())
}
