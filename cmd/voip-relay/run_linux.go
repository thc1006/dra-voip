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
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/relay"
)

// Where run reads endpoint.json and the node socket; tests replace it.
var mountDir = files.MountDir

// runRelay reads endpoint.json, binds the gate, gets an epoch and holds it
// until SIGTERM, which ends the relay before ConfirmStart.
func runRelay(demoMedia, twice bool, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	e, err := relay.ReadEndpoint(mountDir)
	if err != nil {
		return err
	}
	gate, err := relay.BindGate(e.GateIngress)
	if err != nil {
		return fmt.Errorf("gateIngress: %w", err)
	}
	defer func() { _ = gate.Close() }()
	dial := func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", filepath.Join(mountDir, files.SocketName))
	}
	conn, epoch, err := relay.Authorize(ctx, dial)
	if errors.Is(err, context.Canceled) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("AuthorizeStart: %w", err)
	}
	defer func() { _ = conn.Close() }()
	log.Info("holding an epoch", "claim", e.ClaimUID, "device", e.DeviceName, "epoch", epoch)
	if twice {
		// The node must refuse a second epoch while this one is held.
		c, r, err := relay.AuthorizeOnce(ctx, dial)
		if c != nil {
			_ = c.Close()
		}
		log.Info("second AuthorizeStart", "result", r.Result, "detail", r.Detail, "err", err)
	}
	l, err := relay.ServeReady(readySocket)
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	if demoMedia {
		log.Warn("demo media: RTPengine runs without ConfirmStart, for the demo only")
		if err := relay.DemoMedia(ctx, e, gate, log); err != nil {
			return fmt.Errorf("demo media: %w", err)
		}
		return nil
	}
	<-ctx.Done()
	return nil
}
