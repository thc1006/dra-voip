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
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/internal/relay"
)

// Run's endpoint.json and node socket, and the gate's journal; seams for tests.
var mountDir, journalDir = files.MountDir, files.JournalDir

// runRelay checks RTPengine's release if it will run RTPengine, reads
// endpoint.json, binds the gate and gets an epoch. Under protocol 1 it
// is ready and holds the epoch until SIGTERM, which ends the relay before
// ConfirmStart; under protocol 2 it makes the gate's journal, and
// relay.Serve runs the epoch and says when the relay is ready.
func runRelay(demoMedia bool, protocol int, grace time.Duration, acceptRTPengine string, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if demoMedia || protocol == 2 {
		if err := relay.CheckRTPengine(ctx, acceptRTPengine); err != nil {
			return err
		}
	}
	e, err := relay.ReadEndpoint(mountDir)
	if err != nil {
		return err
	}
	gate, err := relay.BindGate(e.GateIngress)
	if err != nil {
		return fmt.Errorf("gateIngress: %w", err)
	}
	defer func() { _ = gate.Close() }()
	node := relay.NewClient(func(ctx context.Context) (net.Conn, error) {
		conn, err := dialNode(ctx)
		if err == nil {
			log.Info("connected to dra-voip-node")
		}
		return conn, err
	}, protocol)
	defer func() { _ = node.Close() }()
	epoch, err := relay.Authorize(ctx, node)
	if errors.Is(err, context.Canceled) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("AuthorizeStart: %w", err)
	}
	log.Info("holding an epoch", "claim", e.ClaimUID, "device", e.DeviceName, "epoch", epoch)
	if protocol == 2 && !demoMedia {
		// A test build's faults.json is written into the claim's own directory.
		fault.SetDir(journalDir)
		j, err := journal.Create(filepath.Join(journalDir, files.JournalName), journal.Size)
		if err != nil {
			return err
		}
		defer func() { _ = j.Close() }()
		return relay.Serve(ctx, e, gate, j, node, epoch, grace, readySocket, log)
	}
	l, err := relay.ServeReady(readySocket)
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	if demoMedia {
		log.Warn("demo media: RTPengine runs without ConfirmStart, for demos and tests only")
		return relay.DemoMedia(ctx, e, gate, log)
	}
	<-ctx.Done()
	return nil
}

func dialNode(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", filepath.Join(mountDir, files.SocketName))
}
