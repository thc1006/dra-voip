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

package voice

import (
	"context"

	"github.com/thc1006/dra-voip/experimental/voice/substrate"
	"github.com/thc1006/dra-voip/experimental/voice/wire"
)

// actorClient is a substrate.Client, or a fake.
type actorClient interface {
	Get(ctx context.Context, name string) (substrate.Actor, error)
	Resume(ctx context.Context, a substrate.Actor) (substrate.Actor, error)
	Proxy(ctx context.Context, a substrate.Actor, fn func(string) error) error
}

// ActorBackend asks the Actor Name as long as it has the UID the operator
// gave, so that a new Actor under an old name gets no turn.
type ActorBackend struct {
	Client    actorClient
	Name, UID string
}

func assignmentOf(a substrate.Actor) Assignment {
	return Assignment{a.UID, a.Activation, a.WorkerUID}
}

func (b ActorBackend) get(ctx context.Context) (substrate.Actor, error) {
	a, err := b.Client.Get(ctx, b.Name)
	if err != nil {
		return substrate.Actor{}, err
	}
	if a.UID != b.UID {
		return substrate.Actor{}, errAssignment
	}
	return a, nil
}

// Select returns the activation and worker of the Actor, which it resumes if
// it is suspended.
func (b ActorBackend) Select(ctx context.Context) (Assignment, error) {
	a, err := b.get(ctx)
	if err != nil {
		return Assignment{}, err
	}
	if a.State == substrate.Suspended {
		if a, err = b.Client.Resume(ctx, a); err != nil {
			return Assignment{}, err
		}
	}
	if a.State != substrate.Running {
		return Assignment{}, errAssignment
	}
	return assignmentOf(a), nil
}

// Ask sends the turn if the Actor still has the activation and worker want.
func (b ActorBackend) Ask(ctx context.Context, want Assignment, in wire.Turn) (string, error) {
	a, err := b.get(ctx)
	if err != nil {
		return "", err
	}
	if a.State != substrate.Running || assignmentOf(a) != want {
		return "", errAssignment
	}
	var text string
	err = b.Client.Proxy(ctx, a, func(url string) (err error) {
		text, err = wire.Ask(ctx, url, in)
		return err
	})
	if err != nil {
		return "", err
	}
	return text, nil
}
