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

package relay

import (
	"errors"
	"io"
	"net"
	"os"
	"time"
)

// ReadySocket is in the container's private emptyDir; it opens no
// network listener.
const ReadySocket = "/run/voip-relay/ready.sock"

const ready = "ready\n"

// ServeReady answers every connection to path with "ready" until the
// returned listener is closed. The relay listens only once it is ready.
func ServeReady(path string) (net.Listener, error) {
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(c, ready)
			_ = c.Close()
		}
	}()
	return l, nil
}

// Probe reports whether the relay listening on path is ready.
func Probe(path string) error {
	c, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if err := c.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return err
	}
	b, err := io.ReadAll(io.LimitReader(c, int64(len(ready)+1)))
	if err != nil {
		return err
	}
	if string(b) != ready {
		return errors.New("relay answered " + string(b))
	}
	return nil
}

// Install copies the running binary to dst, which the main container runs.
func Install(dst string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	src, err := os.Open(self)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, src); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
