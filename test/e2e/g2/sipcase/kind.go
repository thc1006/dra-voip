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
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	e2ekind "github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// stopWait is how long a stopped UA has to end its call with a BYE and
// write exit-status: past the BYE's Timer F, 64*T1 = 32 s (RFC 3261
// 17.1.2.2).
const stopWait = 40 * time.Second

// kind places one variant's scripted UAs on t's network: the callee, then,
// once it has bound its SIP socket, the caller, each in G0a's pjsua
// container running sipua with its script, empty for none. It lays out
// dir, absolute: each UA's in and out, triggers, where the driver creates
// the files the scripts wait for, and t in topology.json. It fails if dir
// has triggers already or the callee has not bound within limit, stops a UA
// that has not exited within limit of the wait for it, after noteStop, and
// removes both containers.
func kind(ctx context.Context, rt *containers.Runtime, t topology.Topology, dir, sipua, caller, callee string, scripts map[string]string, limit time.Duration) (err error) {
	bin, err := os.ReadFile(sipua)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// Not MkdirAll: the scripts would not wait for an earlier call's triggers.
	if err := os.Mkdir(filepath.Join(dir, "triggers"), 0o755); err != nil {
		return err
	}
	top, err := json.Marshal(t)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "topology.json"), top, 0o644); err != nil {
		return err
	}
	to, err := t.UA(callee)
	if err != nil {
		return err
	}
	started := map[string]string{} // UA to container
	defer func() {
		for _, c := range started {
			err = errors.Join(err, rt.Remove(context.WithoutCancel(ctx), c))
		}
	}()
	for _, name := range []string{callee, caller} {
		ua, err := t.UA(name)
		if err != nil {
			return err
		}
		in := filepath.Join(dir, name, "in")
		err = errors.Join(os.MkdirAll(in, 0o755), os.MkdirAll(filepath.Join(dir, name, "out"), 0o755),
			os.WriteFile(filepath.Join(in, "sipua"), bin, 0o755))
		if s := scripts[name]; s != "" && err == nil {
			var b []byte
			if b, err = readScript(s, uri(to)); err == nil {
				err = os.WriteFile(filepath.Join(in, "script.json"), b, 0o644)
			}
		}
		if err != nil {
			return err
		}
		s := g0a.UASpec(t, dir, nil, ua, nil)
		s.Args = sipuaArgs(t, ua, scripts[name] != "")
		// The next container at this IP gets the same MAC: a node may still
		// have the old one, and a callee that sends nothing does not correct it.
		ip := ua.IP.As4()
		s.MAC = append(net.HardwareAddr{0x0a, 0x64}, ip[:]...)
		s.Mounts = append(s.Mounts, containers.Mount{Host: filepath.Join(dir, "triggers"), Container: "/triggers", ReadOnly: true})
		// Recorded first: a start that fails may leave the container.
		started[name] = s.Name
		if err := rt.Start(ctx, s); err != nil {
			return err
		}
		if name != callee {
			continue
		}
		// sipua creates sip.log once its SIP and RTP sockets are bound.
		log := filepath.Join(dir, name, "out", "sip.log")
		_, ok := e2ekind.WaitFor(limit, func() bool { _, err := os.Stat(log); return err == nil || ctx.Err() != nil })
		if err := ctx.Err(); err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%s did not bind its SIP socket within %v: no %s", name, limit, log)
		}
	}
	var errs []error
	for _, name := range []string{caller, callee} {
		// Each UA has its own limit: the callee takes the BYE of a stopped caller.
		wctx, cancel := context.WithTimeout(ctx, limit)
		code, err := rt.Wait(wctx, started[name])
		cancel()
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s did not exit within %v: %w", name, limit, err), noteStop(dir, name),
				rt.Stop(context.WithoutCancel(ctx), started[name], stopWait))
		case code != 0:
			errs = append(errs, fmt.Errorf("%s exited with %d", name, code))
		}
	}
	return errors.Join(errs...)
}

// noteStop writes the time to dir's UA/stopped, before the driver stops ua:
// the UA then ends its call itself, with a BYE, a CANCEL or a 480.
func noteStop(dir, ua string) error {
	return os.WriteFile(filepath.Join(dir, ua, "stopped"), []byte(time.Now().UTC().Format(time.RFC3339Nano)+"\n"), 0o644)
}

// sipuaArgs is the command line of sipua in ua's container on t's
// network, given the script /in/script.json if script.
func sipuaArgs(t topology.Topology, ua topology.UA, script bool) []string {
	proxy := t.Kamailio.IP
	if t.Registrar.IsValid() {
		proxy = t.Registrar
	}
	args := []string{"/in/sipua", "-ua", ua.Name, "-addr", netip.AddrPortFrom(ua.IP, cmp.Or(ua.SIPPort, 5060)).String(),
		"-proxy", netip.AddrPortFrom(proxy, 5060).String(), "-rtp", strconv.Itoa(int(ua.RTPPort)),
		"-tone", strconv.Itoa(ua.Tone), "-out", "/out"}
	if script {
		args = append(args, "-script", "/in/script.json")
	}
	if t.Registrar.IsValid() {
		args = append(args, "-realm", t.Realm)
		// The masked password, as the container's Spec has it.
		args = slices.AppendSeq(args, maps.Keys(g0a.Secrets(ua)))
	}
	return args
}

// uri is ua at its address on this network.
func uri(ua topology.UA) string {
	u := "sip:" + ua.Name + "@" + ua.IP.String()
	if ua.SIPPort != 0 {
		u += ":" + strconv.Itoa(int(ua.SIPPort))
	}
	return u
}

// sendTo has each invite step call to.
func sendTo(steps []map[string]any, to string) {
	for _, s := range steps {
		if s["action"] == "invite" {
			s["to"] = to
		}
	}
}

// readScript reads the script at path with each invite step calling to,
// keeping the other fields.
func readScript(path, to string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var steps []map[string]any
	if err := json.Unmarshal(b, &steps); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	sendTo(steps, to)
	return json.Marshal(steps)
}
