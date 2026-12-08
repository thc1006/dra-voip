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

// Command voip-controller answers the witness requests of the nodes.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"k8s.io/client-go/kubernetes"

	"github.com/thc1006/dra-voip/internal/controller"
	"github.com/thc1006/dra-voip/internal/kube"
)

func main() { os.Exit(run(os.Args[1:], os.Stderr)) }

// newClient connects to the cluster; a seam for tests.
var newClient = func(kubeconfig string) (controller.Client, error) {
	cfg, err := kube.RESTConfig(kubeconfig)
	if err != nil {
		return nil, err
	}
	eo, err := kube.NewEO(cfg)
	if err != nil {
		return nil, err
	}
	kc, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return controller.NewKube(eo, kc.CoreV1(), os.Getenv("POD_NAMESPACE"), os.Getenv("POD_NAME"))
}

// run returns 2 for a usage error and 1 when the controller stops on an
// error.
func run(args []string, stderr io.Writer) int {
	f := flag.NewFlagSet("voip-controller", flag.ContinueOnError)
	f.SetOutput(stderr)
	source := f.String("witness-source", "", "kamailio, or none to answer witnesses without Kamailio (required)")
	kubeconfig := f.String("kubeconfig", "", "kubeconfig file; in a Pod, the in-cluster config")
	if err := f.Parse(args); err != nil {
		return 2
	}
	warn := func(err error) { _, _ = fmt.Fprintf(stderr, "voip-controller: %v\n", err) }
	if f.NArg() > 0 {
		warn(fmt.Errorf("unexpected argument %q", f.Arg(0)))
		return 2
	}
	if _, err := controller.ParseWitnessSource(*source); err != nil {
		warn(err)
		return 2
	}
	c, err := newClient(*kubeconfig)
	if err != nil {
		warn(err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log := slog.New(slog.NewTextHandler(stderr, nil))
	if err := controller.Run(ctx, controller.Config{WitnessSource: *source, Client: c, Log: log}); err != nil && ctx.Err() == nil {
		warn(err)
		return 1
	}
	return 0
}
