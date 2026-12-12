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

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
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
	// Watch sends every EndpointOwnership, and each one again when it
	// changes and at each resync, within seconds.
	Watch(ctx context.Context) (<-chan Ownership, error)
	// Answer replaces the record's status.witness with w if the record is
	// still at rv, and fails with ErrConflict if not.
	Answer(ctx context.Context, name, rv string, w Witness) error
	// Warn records a warning Event about the controller.
	Warn(ctx context.Context, reason, message string) error
}

// ErrConflict is the error of an Answer to a record that changed.
var ErrConflict = errors.New("changed since it was read")

// witnessWait is how long a node waits for a witness. Once it has passed,
// the node has given up on the request, and a write is of no use.
const witnessWait = 3 * time.Second

// answerRetry is when a write that failed for a reason other than a
// changed record is tried again.
const answerRetry = witnessWait / 3

// Config configures Run.
type Config struct {
	WitnessSource string
	Client        Client
	Log           *slog.Logger
}

// ParseWitnessSource checks a --witness-source, which has no default.
func ParseWitnessSource(s string) (string, error) {
	switch s {
	case v1alpha1.WitnessSourceNone, v1alpha1.WitnessSourceKamailio:
		return s, nil
	case "":
		return "", errors.New("--witness-source is required: kamailio, or none to run without Kamailio")
	}
	return "", fmt.Errorf("--witness-source %q is neither kamailio nor none", s)
}

// Run answers witness requests until ctx ends. Only witnesses of source
// none are the controller's; the Kamailio executor writes the others.
func Run(ctx context.Context, cfg Config) error {
	if cfg.WitnessSource != v1alpha1.WitnessSourceNone {
		return fmt.Errorf("witness source %q: voip-controller answers only witnesses of source none", cfg.WitnessSource)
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
	// Writes that failed for a reason other than a changed record, with the
	// time of the first failure; a change of the record replaces its entry.
	type retryable struct {
		o     Ownership
		since time.Time
	}
	failed := map[string]retryable{}
	var retry <-chan time.Time
	answer := func(o Ownership, since time.Time) {
		if o.RequestNonce == "" || o.RequestNonce == o.WitnessNonce {
			return
		}
		// The read time is this process's CLOCK_REALTIME.
		w := Witness{Nonce: o.RequestNonce, Source: v1alpha1.WitnessSourceNone, ReadTime: time.Now().UTC().Format(time.RFC3339Nano)}
		err := cfg.Client.Answer(ctx, o.Name, o.ResourceVersion, w)
		if err == nil {
			return
		}
		if errors.Is(err, ErrConflict) {
			// A record that changed comes again from the watch.
			log.Warn("witness not written", "record", o.Name, "err", err)
			return
		}
		if since.IsZero() {
			since = time.Now()
			log.Warn("witness not written, trying again", "record", o.Name, "err", err)
		}
		if time.Since(since)+answerRetry < witnessWait {
			failed[o.Name] = retryable{o, since}
			if retry == nil {
				retry = time.After(answerRetry)
			}
		}
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-retry:
			retry = nil
			again := failed
			failed = map[string]retryable{}
			for _, r := range again {
				answer(r.o, r.since)
			}
		case o, ok := <-updates:
			if !ok {
				return errors.New("the watch of EndpointOwnerships ended")
			}
			delete(failed, o.Name)
			answer(o, time.Time{})
		}
	}
}
