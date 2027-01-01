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
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// probeOutput is what voice-worker -probe prints.
const probeOutput = `{"checksum":193585914,"probe":"voice-v1","samples":16000}` + "\n"

func checkProbe(out []byte) error {
	if string(out) != probeOutput {
		return fmt.Errorf("the worker printed %.200q", out)
	}
	return nil
}

// local runs each probe as a process.
type local struct{ worker, sum string }

func hash(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(b)), nil
}

func newLocal(c config) (*local, error) {
	if c.Worker == "" || c.AllowPods || c.Context+c.Namespace+c.Node+c.Image+c.GVisor+c.VM != "" {
		return nil, errors.New("local mode needs -worker and no flag of cluster mode")
	}
	path, err := filepath.Abs(c.Worker)
	if err != nil {
		return nil, err
	}
	sum, err := hash(path)
	return &local{path, sum}, err
}

func (l *local) probe(ctx context.Context, s *sample) error {
	cmd := exec.CommandContext(ctx, l.worker, "-probe")
	cmd.WaitDelay = time.Second
	cmd.Env = []string{"GOMAXPROCS=1"} // as in the Pods
	start := time.Now()
	out, err := cmd.Output()
	s.ElapsedNS = time.Since(start).Nanoseconds()
	if err != nil {
		return err
	}
	return checkProbe(out)
}

func (l *local) check(context.Context) error {
	sum, err := hash(l.worker)
	if err == nil && sum != l.sum {
		err = errors.New("the worker binary changed during the run")
	}
	return err
}
