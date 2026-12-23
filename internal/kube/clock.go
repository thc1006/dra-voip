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

package kube

import (
	"log/slog"
	"net/http"
	"sync"
	"time"

	"k8s.io/client-go/rest"
)

// ClockOffset returns how far the local clock is ahead of the server
// that sent the HTTP Date date in its response to a request sent at sent
// and answered at received. It is in whole seconds, as Date is, and off
// by up to a second plus half the round trip.
func ClockOffset(date string, sent, received time.Time) (time.Duration, error) {
	d, err := http.ParseTime(date)
	if err != nil {
		return 0, err
	}
	// The server's clock read between d and d+1s at some time between
	// sent and received.
	mid := sent.Add(received.Sub(sent) / 2)
	return mid.Sub(d.Add(time.Second / 2)).Round(time.Second), nil
}

// A Clock passes the ClockOffset of each API response to Set, in seconds.
// While the offset is a second or more ahead, or more than Margin behind,
// it logs a warning at most once a minute.
type Clock struct {
	Margin time.Duration
	Set    func(seconds float64)
	Log    *slog.Logger

	mu     sync.Mutex
	warned time.Time
}

// Watch makes the clients of cfg report their responses to c.
func (c *Clock) Watch(cfg *rest.Config) {
	cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper { return clockTripper{rt, c} })
}

func (c *Clock) observe(off time.Duration, now time.Time) {
	c.Set(off.Seconds())
	if off < time.Second && off >= -c.Margin {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Sub(c.warned) < time.Minute {
		return
	}
	c.warned = now
	c.Log.Warn("the clock differs from the API server's", "offset", off)
}

type clockTripper struct {
	rt http.RoundTripper
	c  *Clock
}

func (t clockTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	sent := time.Now()
	resp, err := t.rt.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	received := time.Now()
	if off, err := ClockOffset(resp.Header.Get("Date"), sent, received); err == nil {
		t.c.observe(off, received)
	}
	return resp, nil
}

func (t clockTripper) WrappedRoundTripper() http.RoundTripper { return t.rt }
