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

// Package controller is the voip-controller, which answers the nodes'
// witness requests.
package controller

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// Witness sources, the values of --witness-source.
const (
	SourceKamailio = "kamailio"
	SourceNone     = "none"
)

// Ownership is what the controller reads of an EndpointOwnership.
type Ownership struct {
	Name, ResourceVersion string
	// The nonces of status.witnessRequest and status.witness.
	RequestNonce, WitnessNonce string
}

// Witness is a status.witness; it has no dialog counts.
type Witness struct {
	Nonce, Source, KamailioToken, ReadTime string
}

// Client watches EndpointOwnerships and writes their witnesses.
type Client interface {
	// Watch sends every EndpointOwnership, and each one again when it changes.
	Watch(ctx context.Context) (<-chan Ownership, error)
	// Answer replaces the record's status.witness with w if the record is
	// still at rv.
	Answer(ctx context.Context, name, rv string, w Witness) error
	// Warn records a warning Event about the controller.
	Warn(ctx context.Context, reason, message string) error
}

// Config configures Run.
type Config struct {
	WitnessSource string
	Client        Client
	Log           *slog.Logger
}

// ParseWitnessSource checks a --witness-source, which has no default.
func ParseWitnessSource(s string) (string, error) {
	switch s {
	case SourceKamailio, SourceNone:
		return s, nil
	case "":
		return "", errors.New("--witness-source is required: kamailio, or none to run without Kamailio")
	}
	return "", fmt.Errorf("--witness-source %q is neither kamailio nor none", s)
}

// Run answers witness requests until ctx ends.
func Run(ctx context.Context, cfg Config) error {
	src, err := ParseWitnessSource(cfg.WitnessSource)
	if err != nil {
		return err
	}
	if src == SourceKamailio {
		return errors.New("--witness-source kamailio: reading Kamailio is not implemented")
	}
	log := cmp.Or(cfg.Log, slog.Default())
	const msg = "witness source none: witnesses cover no Kamailio dialogs, so production must not use it"
	log.Warn(msg)
	if err := cfg.Client.Warn(ctx, "WitnessSourceNone", msg); err != nil {
		log.Warn("event not recorded", "err", err)
	}
	updates, err := cfg.Client.Watch(ctx)
	if err != nil {
		return err
	}
	for {
		var o Ownership
		var ok bool
		select {
		case <-ctx.Done():
			return ctx.Err()
		case o, ok = <-updates:
		}
		if !ok {
			return errors.New("the watch of EndpointOwnerships ended")
		}
		if o.RequestNonce == "" || o.RequestNonce == o.WitnessNonce {
			continue
		}
		// The read time is this process's CLOCK_REALTIME.
		w := Witness{Nonce: o.RequestNonce, Source: SourceNone, ReadTime: time.Now().UTC().Format(time.RFC3339Nano)}
		if err := cfg.Client.Answer(ctx, o.Name, o.ResourceVersion, w); err != nil {
			// A record that changed comes again from the watch.
			log.Warn("witness not written", "record", o.Name, "err", err)
		}
	}
}
