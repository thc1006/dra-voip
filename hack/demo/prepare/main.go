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

// Command prepare sends the kubelet's NodePrepareResources for one claim
// to dra-voip-node's plugin socket on this node and prints the reply as
// JSON. It exits 1 when the reply gives the claim no devices. It is for
// the demo, which runs it in a kind node to prepare a claim again.
//
// Usage: prepare -namespace NS -name NAME -uid UID
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	drapb "k8s.io/kubelet/pkg/apis/dra/v1"

	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// socket is where kubeletplugin serves the driver's DRA service.
const socket = "/var/lib/kubelet/plugins/" + endpoint.DriverName + "/dra.sock"

func main() { os.Exit(cli(os.Args[1:], socket, os.Stdout, os.Stderr)) }

func cli(args []string, socket string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("prepare", flag.ContinueOnError)
	fs.SetOutput(stderr)
	ns := fs.String("namespace", "", "the claim's namespace")
	name := fs.String("name", "", "the claim's name")
	uid := fs.String("uid", "", "the claim's UID")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *ns == "" || *name == "" || *uid == "" || fs.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, "usage: prepare -namespace NS -name NAME -uid UID")
		return 2
	}
	if err := prepare(socket, &drapb.Claim{Namespace: *ns, Name: *name, Uid: *uid}, stdout); err != nil {
		_, _ = fmt.Fprintf(stderr, "prepare: %v\n", err)
		return 1
	}
	return 0
}

// prepare sends the Prepare of claim to socket and writes the reply to w.
func prepare(socket string, claim *drapb.Claim, w io.Writer) error {
	conn, err := grpc.NewClient("unix://"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	req := &drapb.NodePrepareResourcesRequest{Claims: []*drapb.Claim{claim}}
	reply, err := drapb.NewDRAPluginClient(conn).NodePrepareResources(context.Background(), req)
	if err != nil {
		return err
	}
	b, err := json.Marshal(reply)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "%s\n", b); err != nil {
		return err
	}
	if r := reply.Claims[claim.Uid]; r == nil || r.Error != "" || len(r.Devices) == 0 {
		return fmt.Errorf("claim %s is not prepared", claim.Uid)
	}
	return nil
}
