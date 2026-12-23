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

// Package metrics defines the Prometheus metrics of dra-voip-node,
// voip-controller and voip-kamailio-executor and serves them.
package metrics

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"golang.org/x/net/netutil"
)

// timeout bounds each read, write and idle wait of a connection; Serve
// serves conns connections at once.
const (
	timeout = 5 * time.Second
	conns   = 8
)

// NewRegistry returns a registry of cs and the process's Go runtime and
// process metrics.
func NewRegistry(cs ...prometheus.Collector) *prometheus.Registry {
	r := prometheus.NewRegistry()
	r.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	r.MustRegister(cs...)
	return r
}

// ParseAddress parses the IP:port of a metrics listener. It refuses an
// unspecified or zoned address and port 0, so that one address serves the
// metrics.
func ParseAddress(s string) (netip.AddrPort, error) {
	a, err := netip.ParseAddrPort(s)
	if err != nil {
		return netip.AddrPort{}, err
	}
	if a.Addr().Unmap().IsUnspecified() || a.Addr().Zone() != "" || a.Port() == 0 {
		return netip.AddrPort{}, errors.New("not one address and port")
	}
	return a, nil
}

// Serve serves the metrics of g at /metrics on l until ctx ends, and
// closes l.
func Serve(ctx context.Context, l net.Listener, g prometheus.Gatherer) error {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(g, promhttp.HandlerOpts{}))
	return ServeHandler(ctx, netutil.LimitListener(l, conns), mux)
}

// ServeHandler serves h on l with Serve's timeouts, but any number of
// connections, until ctx ends, and closes l.
func ServeHandler(ctx context.Context, l net.Listener, h http.Handler) error {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: timeout, ReadTimeout: timeout,
		WriteTimeout: timeout, IdleTimeout: timeout, MaxHeaderBytes: 4 << 10}
	defer context.AfterFunc(ctx, func() { _ = srv.Close() })()
	err := srv.Serve(l)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
