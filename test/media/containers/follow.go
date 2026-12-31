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

package containers

import (
	"bytes"
	"context"
	"slices"
	"sync"
)

// logStreams are the logs -f streams of a Runtime, by container name.
type logStreams struct {
	mu sync.Mutex
	m  map[string]*logStream
}

// logStream is what one logs -f has read so far.
type logStream struct {
	mu             sync.Mutex
	stdout, stderr bytes.Buffer
	failed         bool
	stop           context.CancelFunc
	done           chan struct{}
}

// streamWriter appends to one buffer of s.
type streamWriter struct {
	s *logStream
	b *bytes.Buffer
}

func (w streamWriter) Write(p []byte) (int, error) {
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	return w.b.Write(p)
}

// follow starts a logs -f stream of name that ends with ctx or at Remove.
// Without one, Followed reports false and callers read Logs.
func (r *Runtime) follow(ctx context.Context, name string) {
	if r.logs == nil {
		return
	}
	ctx, stop := context.WithCancel(ctx)
	s := &logStream{stop: stop, done: make(chan struct{})}
	attach := r.Attach
	if attach == nil {
		attach = r.attach
	}
	c := attach(ctx, append(r.Global(), "logs", "-f", name)...)
	c.Stdout, c.Stderr = streamWriter{s, &s.stdout}, streamWriter{s, &s.stderr}
	if err := c.Start(); err != nil {
		stop()
		return
	}
	go func() {
		err := c.Wait()
		s.mu.Lock()
		s.failed = err != nil
		s.mu.Unlock()
		close(s.done)
	}()
	r.logs.mu.Lock()
	r.logs.m[name] = s
	r.logs.mu.Unlock()
}

// unfollow stops the stream of name, if any, and waits for it to end.
func (r *Runtime) unfollow(name string) {
	if r.logs == nil {
		return
	}
	r.logs.mu.Lock()
	s := r.logs.m[name]
	delete(r.logs.m, name)
	r.logs.mu.Unlock()
	if s != nil {
		s.stop()
		<-s.done
	}
}

// Followed returns what the stream of a container that Start started with
// FollowLogs has read, stdout followed by stderr as Logs returns them. It
// reports false if there is no such stream or it failed or was stopped.
func (r *Runtime) Followed(name string) ([]byte, bool) {
	if r.logs == nil {
		return nil, false
	}
	r.logs.mu.Lock()
	s := r.logs.m[name]
	r.logs.mu.Unlock()
	if s == nil {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed {
		return nil, false
	}
	return slices.Concat(s.stdout.Bytes(), s.stderr.Bytes()), true
}

// ReadLog returns Followed, or Logs of a container without a working stream.
func (r *Runtime) ReadLog(ctx context.Context, name string) ([]byte, error) {
	if log, ok := r.Followed(name); ok {
		return log, nil
	}
	return r.Logs(ctx, name)
}
