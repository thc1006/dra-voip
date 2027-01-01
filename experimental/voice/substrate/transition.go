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

package substrate

import (
	"context"
	"errors"
	"fmt"
)

// confirm reads a again and fails if anything of it changed.
func (c Client) confirm(ctx context.Context, a Actor) error {
	got, err := c.Get(ctx, a.Name)
	if err != nil {
		return err
	}
	if got != a {
		return fmt.Errorf("actor %s changed since it was read", a.Name)
	}
	return nil
}

// Create makes a suspended Actor from template.
func (c Client) Create(ctx context.Context, name, template string) (Actor, error) {
	if !label.MatchString(template) {
		return Actor{}, fmt.Errorf("template %q is not a DNS label", template)
	}
	a, err := c.call(ctx, "create", name, "--template", template)
	if err != nil {
		return Actor{}, err
	}
	if a.Template != template || a.State != Suspended {
		return Actor{}, fmt.Errorf("created Actor has template %s and state %s", a.Template, a.State)
	}
	return a, c.confirm(ctx, a)
}

func (c Client) transition(ctx context.Context, a Actor, verb, want string, flags ...string) (Actor, error) {
	if err := c.confirm(ctx, a); err != nil {
		return Actor{}, err
	}
	b, err := c.call(ctx, verb, a.Name, flags...)
	if err != nil {
		return Actor{}, err
	}
	if b.UID != a.UID || b.Template != a.Template || b.Version <= a.Version || b.State != want {
		return Actor{}, fmt.Errorf("%s of Actor %s gave another Actor, no new version or state %s", verb, a.Name, b.State)
	}
	return b, c.confirm(ctx, b)
}

// Resume starts the suspended Actor a on a worker of the pool.
func (c Client) Resume(ctx context.Context, a Actor) (Actor, error) {
	if a.State != Suspended {
		return Actor{}, errors.New("resume needs a suspended Actor")
	}
	return c.transition(ctx, a, "resume", Running)
}

// Suspend suspends the running Actor a and returns once its new snapshot is
// in storage.
func (c Client) Suspend(ctx context.Context, a Actor) (Actor, error) {
	if a.State != Running {
		return Actor{}, errors.New("suspend needs a running Actor")
	}
	b, err := c.transition(ctx, a, "suspend", Suspended, "--mode=sync")
	if err != nil {
		return Actor{}, err
	}
	if b.Generation <= a.Generation || b.Snapshot == "" || b.Snapshot == a.Snapshot {
		return Actor{}, errors.New("suspend left no new complete snapshot")
	}
	return b, nil
}

// Replace starts a new Actor under another name and leaves old as it is.
func (c Client) Replace(ctx context.Context, old Actor, name, template string) (Actor, error) {
	if old.Name == name || (old.State != Suspended && old.State != Crashed) {
		return Actor{}, errors.New("replace needs a new name and an old Actor that does not run")
	}
	if err := c.confirm(ctx, old); err != nil {
		return Actor{}, err
	}
	a, err := c.Create(ctx, name, template)
	if err != nil {
		return Actor{}, err
	}
	if a.UID == old.UID {
		return Actor{}, errors.New("the new Actor has the UID of the old one")
	}
	if a, err = c.Resume(ctx, a); err != nil {
		return Actor{}, err
	}
	return a, c.confirm(ctx, old)
}
