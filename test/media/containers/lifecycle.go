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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Exec runs a command in a running container.
func (r *Runtime) Exec(ctx context.Context, name string, args ...string) error {
	if err := checkName(name); err != nil {
		return err
	}
	_, _, err := r.run(ctx, append([]string{"exec", name}, args...)...)
	return err
}

// ExecOutput is Exec that returns the command's stdout.
func (r *Runtime) ExecOutput(ctx context.Context, name string, args ...string) ([]byte, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	out, _, err := r.run(ctx, append([]string{"exec", name}, args...)...)
	return out, err
}

// Wait waits for a container to exit and returns its exit code.
func (r *Runtime) Wait(ctx context.Context, name string) (int, error) {
	out, _, err := r.run(ctx, "wait", name)
	if err != nil {
		return 0, err
	}
	code, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0, fmt.Errorf("%s wait %s: %w", r.Name, name, err)
	}
	return code, nil
}

// Logs returns a container's stdout followed by its stderr, where RTPengine
// and Kamailio log.
func (r *Runtime) Logs(ctx context.Context, name string) ([]byte, error) {
	stdout, stderr, err := r.run(ctx, "logs", name)
	return append(stdout, stderr...), err
}

// Stop stops a container, killing it after timeout.
func (r *Runtime) Stop(ctx context.Context, name string, timeout time.Duration) error {
	if err := checkName(name); err != nil {
		return err
	}
	_, _, err := r.run(ctx, "stop", "-t", strconv.Itoa(int(timeout.Seconds())), name)
	return err
}

// Pause freezes the processes of a container; Unpause thaws them.
func (r *Runtime) Pause(ctx context.Context, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	_, _, err := r.run(ctx, "pause", name)
	return err
}

// Unpause thaws a container that Pause froze.
func (r *Runtime) Unpause(ctx context.Context, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	_, _, err := r.run(ctx, "unpause", name)
	return err
}

// Remove force-removes a container, after stopping its log stream.
func (r *Runtime) Remove(ctx context.Context, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	r.unfollow(name)
	_, _, err := r.run(ctx, "rm", "-f", name)
	return err
}

// Exists reports whether a container exists.
func (r *Runtime) Exists(ctx context.Context, name string) (bool, error) {
	if r.Name == "docker" {
		return r.listed(ctx, name, "ps", "-a", "--filter", "name=^"+regexp.QuoteMeta(name)+"$", "--format", "{{.Names}}")
	}
	return r.exists(ctx, "container", "exists", name)
}

// ExistsInStorage reports whether a container exists in storage, which
// holds one whose creation was cut short and that libpod does not know.
// docker's daemon removes a container whose create failed, so it has none.
func (r *Runtime) ExistsInStorage(ctx context.Context, name string) (bool, error) {
	if r.Name == "docker" {
		return false, nil
	}
	return r.exists(ctx, "container", "exists", "--external", name)
}

// ImageExists reports whether an image is present locally.
func (r *Runtime) ImageExists(ctx context.Context, ref string) (bool, error) {
	if r.Name == "docker" {
		// docker exits 1 for every failed lookup; only this text means missing.
		_, _, err := r.run(ctx, "image", "inspect", "--format", "{{.Id}}", ref)
		if exit, ok := errors.AsType[*ExitError](err); ok && exit.Code == 1 && strings.Contains(exit.Stderr, "No such image") {
			return false, nil
		}
		return err == nil, err
	}
	return r.exists(ctx, "image", "exists", ref)
}

// listed reports whether name is a line of what args list; docker has no
// exists commands, and its name filters match parts of names.
func (r *Runtime) listed(ctx context.Context, name string, args ...string) (bool, error) {
	out, _, err := r.run(ctx, args...)
	if err != nil {
		return false, err
	}
	return slices.Contains(strings.Fields(string(out)), name), nil
}

// exists maps exit code 1 to false; podman uses 125 for real failures.
func (r *Runtime) exists(ctx context.Context, args ...string) (bool, error) {
	_, _, err := r.run(ctx, args...)
	if exit, ok := errors.AsType[*ExitError](err); ok && exit.Code == 1 {
		return false, nil
	}
	return err == nil, err
}

// ImageLabel returns an image's label, or "" when it is unset.
func (r *Runtime) ImageLabel(ctx context.Context, ref, key string) (string, error) {
	return r.inspect(ctx, "image", ref, `{{index .Config.Labels "`+key+`"}}`)
}

// Version returns the version of the runtime's client.
func (r *Runtime) Version(ctx context.Context) (string, error) {
	out, _, err := r.run(ctx, "version", "--format", "{{.Client.Version}}")
	return strings.TrimSpace(string(out)), err
}

// ImageLabels returns an image's labels.
func (r *Runtime) ImageLabels(ctx context.Context, ref string) (map[string]string, error) {
	out, err := r.inspect(ctx, "image", ref, "{{json .Config.Labels}}")
	var labels map[string]string
	if err == nil {
		err = json.Unmarshal([]byte(out), &labels)
	}
	return labels, err
}

// ImageID returns the ID of the local image ref names.
func (r *Runtime) ImageID(ctx context.Context, ref string) (string, error) {
	id, err := r.inspect(ctx, "image", ref, "{{.Id}}")
	if err == nil && id == "" {
		err = fmt.Errorf("%s inspect: no ID for image %s", r.Name, ref)
	}
	return id, err
}

// ContainerImage returns the ID of the image a container runs.
func (r *Runtime) ContainerImage(ctx context.Context, name string) (string, error) {
	if err := checkName(name); err != nil {
		return "", err
	}
	return r.inspect(ctx, "container", name, "{{.Image}}")
}

// Label returns a container's label, or "" when it is unset.
func (r *Runtime) Label(ctx context.Context, name, key string) (string, error) {
	return r.inspect(ctx, "container", name, `{{index .Config.Labels "`+key+`"}}`)
}

// State is what inspect reports of a container's process. Pid is on the
// host, and 0 once the process exited.
type State struct {
	Running               bool
	Pid, ExitCode         int
	Error                 string
	StartedAt, FinishedAt time.Time
}

// State returns a container's state.
func (r *Runtime) State(ctx context.Context, name string) (State, error) {
	var s State
	if err := checkName(name); err != nil {
		return s, err
	}
	out, err := r.inspect(ctx, "container", name, "{{json .State}}")
	if err == nil {
		err = json.Unmarshal([]byte(out), &s)
	}
	return s, err
}

// MAC returns a container's MAC address on network.
func (r *Runtime) MAC(ctx context.Context, name, network string) (string, error) {
	if err := checkName(name); err != nil {
		return "", err
	}
	mac, err := r.inspect(ctx, "container", name, `{{(index .NetworkSettings.Networks "`+network+`").MacAddress}}`)
	if err == nil && mac == "" {
		err = fmt.Errorf("%s inspect: %s has no MAC address on %s", r.Name, name, network)
	}
	return mac, err
}

// DiedEvents returns the events, one a line, in which the runtime logged
// between since and until that container name died: podman's died event,
// docker's die.
func (r *Runtime) DiedEvents(ctx context.Context, name string, since, until time.Time) (string, error) {
	event := "died"
	if r.Name == "docker" {
		event = "die"
	}
	out, _, err := r.run(ctx, "events", "--filter", "container="+name, "--filter", "event="+event,
		"--since", since.UTC().Format(time.RFC3339Nano), "--until", until.UTC().Format(time.RFC3339Nano))
	return string(out), err
}

func (r *Runtime) inspect(ctx context.Context, kind, name, format string) (string, error) {
	out, _, err := r.run(ctx, kind, "inspect", "--format", format, name)
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(out))
	if v == "<no value>" {
		return "", nil
	}
	return v, nil
}
