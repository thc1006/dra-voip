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

package labctl

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// DownOptions chooses what Down removes. Build empty is the build current
// or pending names.
type DownOptions struct {
	Build string
}

// teardown is what lab teardown proved its own before changing anything.
type teardown struct {
	e Env
	s State
	// a is the build torn down, nil if there is none.
	a *Attempt
	f Found
	v Verdict
}

// prepareDown is the read-only part of teardown: every lab resource on
// the host must be proven the build's, and nothing else may use them,
// before anything changes.
func prepareDown(ctx context.Context, e Env, o DownOptions) (*teardown, error) {
	if o.Build != "" {
		return nil, errors.New("claiming a build with -build is not supported yet")
	}
	s, err := LoadState(e.StateDir)
	if err != nil {
		return nil, err
	}
	t := &teardown{e: e, s: s, a: s.Pending}
	if t.a == nil {
		t.a = s.Current
	}
	if s.Current != nil && s.Pending != nil && s.Current.StateFile.BuildID != s.Pending.StateFile.BuildID {
		return nil, unknown("current names lab build %s and pending %s", s.Current.StateFile.BuildID, s.Pending.StateFile.BuildID)
	}
	if t.f, err = Discover(ctx, e); err != nil {
		return nil, err
	}
	if t.v, err = Classify(ctx, e, t.f, s); err != nil {
		return nil, err
	}
	var why []string
	for _, l := range []struct {
		what  string
		items []string
	}{{"not this lab's", t.v.Foreign}, {"unknown", t.v.Unknown}, {"used by another domain", t.v.Consumers}} {
		for _, it := range l.items {
			why = append(why, l.what+": "+it)
		}
	}
	if len(why) > 0 {
		return nil, fmt.Errorf("nothing changed, as lab resources are not proven this lab's alone:\n\t%s", strings.Join(why, "\n\t"))
	}
	return t, nil
}
