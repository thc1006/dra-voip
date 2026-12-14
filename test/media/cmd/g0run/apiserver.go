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
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/labctl"
)

const apiServerUsage = `usage: g0run apiserver stop|start -state DIR [-timeout 2m] [-lock-fd N]
       g0run apiserver stop|start -dry-run

apiserver stop moves the API server's static Pod manifest on cp out of
kubelet's manifest directory and waits until no kube-apiserver container
runs; apiserver start moves it back and waits until /readyz says ok. It
prints when the manifest was moved and when the change was seen, as
JSON. It takes the lab lock, or with -lock-fd the one its parent holds
on fd N. A revert of the lab to its base snapshot puts the manifest back
too. With -dry-run it prints the commands on cp and runs none.
Exit status: 0 when the change was seen in time, 1 otherwise, 2 for a
usage error.`

// changeAPIServer is a seam for tests.
var changeAPIServer = map[string]func(context.Context, g0b.Deps, time.Duration) (g0b.APIServerChange, error){
	"stop": g0b.StopAPIServer, "start": g0b.StartAPIServer,
}

func apiServerMain(args []string, stdout, stderr io.Writer) int {
	warn := func(err error) { _, _ = fmt.Fprintf(stderr, "g0run apiserver: %v\n", err) }
	if len(args) == 0 || changeAPIServer[args[0]] == nil {
		warn(fmt.Errorf("no stop or start\n%s", apiServerUsage))
		return 2
	}
	verb := args[0]
	f := flag.NewFlagSet("apiserver", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	state, timeout := f.String("state", "", ""), f.Duration("timeout", 2*time.Minute, "")
	dry, lockFD := f.Bool("dry-run", false, ""), f.Int("lock-fd", -1, "")
	err := f.Parse(args[1:])
	if err == nil && (f.NArg() > 0 || !*dry && *state == "" || *timeout <= 0) {
		err = errors.New("needs -state, or -dry-run, and a positive -timeout")
	}
	if err != nil {
		warn(fmt.Errorf("%w\n%s", err, apiServerUsage))
		return 2
	}
	if *dry {
		from, to, wait := g0b.APIServerManifest, g0b.APIServerStopped, "sudo -n crictl ps --name ^kube-apiserver$ --state running -q, until empty"
		if verb == "start" {
			from, to, wait = to, from, "sudo -n kubectl --kubeconfig /etc/kubernetes/admin.conf get --raw /readyz, until ok"
		}
		_, err = fmt.Fprintf(stdout, "cp: sudo -n mv -- %s %s\ncp: %s, for up to %v\n", from, to, wait, *timeout)
		if err != nil {
			warn(err)
			return 1
		}
		return 0
	}
	c, err := runAPIServer(verb, *state, *lockFD, *timeout)
	b, jerr := json.Marshal(c)
	if jerr == nil {
		_, jerr = fmt.Fprintf(stdout, "%s\n", b)
	}
	if err = errors.Join(err, jerr); err != nil {
		warn(err)
		return 1
	}
	return 0
}

// runAPIServer makes the change under the lab lock.
func runAPIServer(verb, state string, lockFD int, timeout time.Duration) (g0b.APIServerChange, error) {
	state, err := filepath.Abs(state)
	if err != nil {
		return g0b.APIServerChange{}, err
	}
	var lock *os.File
	if lockFD >= 0 {
		lock, err = labctl.InheritedLock(lockFD)
	} else {
		lock, err = labctl.Lock("g0run apiserver", state)
	}
	if err != nil {
		return g0b.APIServerChange{}, err
	}
	defer func() { _ = lock.Close() }()
	return changeAPIServer[verb](context.Background(), labDeps(state), timeout)
}
