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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	drapb "k8s.io/kubelet/pkg/apis/dra/v1"
)

const uid = "0f6c8a52-3d1e-4b7a-9c2f-5e8d1a7b3c40"

var args = []string{"-namespace", "voip-ns1", "-name", "relay-1-endpoint-x7k2p", "-uid", uid}

// plugin answers each Prepare with reply, each Unprepare with
// unprepared, and passes on the requests.
type plugin struct {
	drapb.UnimplementedDRAPluginServer
	reply      *drapb.NodePrepareResourcesResponse
	unprepared *drapb.NodeUnprepareResourcesResponse
	got        chan *drapb.NodePrepareResourcesRequest
	err        error
	stuck      bool
	gotU       chan *drapb.NodeUnprepareResourcesRequest
}

func (p *plugin) NodeUnprepareResources(ctx context.Context, req *drapb.NodeUnprepareResourcesRequest) (*drapb.NodeUnprepareResourcesResponse, error) {
	p.gotU <- req
	if p.stuck {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return p.unprepared, p.err
}

func (p *plugin) NodePrepareResources(_ context.Context, req *drapb.NodePrepareResourcesRequest) (*drapb.NodePrepareResourcesResponse, error) {
	p.got <- req
	return p.reply, nil
}

// serve runs a plugin that answers with reply and returns its socket.
func serve(t *testing.T, reply *drapb.NodePrepareResourcesResponse) (string, *plugin) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "dra.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	p := &plugin{reply: reply, got: make(chan *drapb.NodePrepareResourcesRequest, 1), gotU: make(chan *drapb.NodeUnprepareResourcesRequest, 1)}
	s := grpc.NewServer()
	drapb.RegisterDRAPluginServer(s, p)
	go func() { _ = s.Serve(l) }()
	t.Cleanup(s.Stop)
	return sock, p
}

func TestPrepare(t *testing.T) {
	sock, p := serve(t, &drapb.NodePrepareResourcesResponse{Claims: map[string]*drapb.NodePrepareResourceResponse{uid: {
		Devices: []*drapb.Device{{RequestNames: []string{"endpoint"}, PoolName: "worker", DeviceName: "ep-f61a6f48406132a702f67b14",
			CdiDeviceIds: []string{"dra.voip/endpoint=claim-" + uid}}}}}})
	var stdout, stderr bytes.Buffer
	if rc := cli(args, sock, &stdout, &stderr); rc != 0 {
		t.Fatalf("exit %d, stderr %q", rc, stderr.String())
	}
	want := `{"claims":{"` + uid + `":{"devices":[{"request_names":["endpoint"],"pool_name":"worker",` +
		`"device_name":"ep-f61a6f48406132a702f67b14","cdi_device_ids":["dra.voip/endpoint=claim-` + uid + `"]}]}}}` + "\n"
	if stdout.String() != want {
		t.Errorf("stdout\n%s\nwant\n%s", stdout.String(), want)
	}
	c := (<-p.got).Claims
	if len(c) != 1 || c[0].Namespace != "voip-ns1" || c[0].Name != "relay-1-endpoint-x7k2p" || c[0].Uid != uid {
		t.Errorf("request claims %v, want only voip-ns1/relay-1-endpoint-x7k2p %s", c, uid)
	}
}

func TestPrepareNotPrepared(t *testing.T) {
	for _, c := range []struct {
		name  string
		reply map[string]*drapb.NodePrepareResourceResponse
	}{
		{"error", map[string]*drapb.NodePrepareResourceResponse{uid: {Error: "BlockHeld"}}},
		{"claim missing", nil},
	} {
		sock, _ := serve(t, &drapb.NodePrepareResourcesResponse{Claims: c.reply})
		var stdout, stderr bytes.Buffer
		rc := cli(args, sock, &stdout, &stderr)
		if rc != 1 || !strings.Contains(stderr.String(), "is not prepared") || !strings.HasPrefix(stdout.String(), `{`) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want 1, the reply and why", c.name, rc, stdout.String(), stderr.String())
		}
	}
}

func TestUnprepare(t *testing.T) {
	for _, c := range []struct {
		name   string
		reply  map[string]*drapb.NodeUnprepareResourceResponse
		rc     int
		stdout string
	}{
		{"done", map[string]*drapb.NodeUnprepareResourceResponse{uid: {}}, 0, `{"claims":{"` + uid + `":{}}}` + "\n"},
		{"error", map[string]*drapb.NodeUnprepareResourceResponse{uid: {Error: "busy"}}, 1, `{"claims":{"` + uid + `":{"error":"busy"}}}` + "\n"},
		{"claim missing", nil, 1, "{}\n"},
	} {
		sock, p := serve(t, nil)
		p.unprepared = &drapb.NodeUnprepareResourcesResponse{Claims: c.reply}
		var stdout, stderr bytes.Buffer
		if rc := cli(append([]string{"-unprepare"}, args...), sock, &stdout, &stderr); rc != c.rc || stdout.String() != c.stdout {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want %d and %q", c.name, rc, stdout.String(), stderr.String(), c.rc, c.stdout)
		}
		select {
		case req := <-p.gotU:
			if got := req.Claims; len(got) != 1 || got[0].Namespace != "voip-ns1" || got[0].Name != "relay-1-endpoint-x7k2p" || got[0].Uid != uid {
				t.Errorf("%s: request claims %v, want only voip-ns1/relay-1-endpoint-x7k2p %s", c.name, got, uid)
			}
		default:
			t.Errorf("%s: no Unprepare was sent", c.name)
		}
	}
}

func TestPrepareUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if rc := cli(args[:4], "/nonexistent", &stdout, &stderr); rc != 2 || !strings.Contains(stderr.String(), "usage") {
		t.Errorf("without -uid: exit %d, stderr %q; want 2 and the usage", rc, stderr.String())
	}
}

// An Unprepare whose RPC fails prints the error, for the judge to read.
func TestUnprepareRPCFails(t *testing.T) {
	sock, p := serve(t, nil)
	p.err = errors.New("state.db is closed")
	var stdout, stderr bytes.Buffer
	if code := cli(append([]string{"-unprepare"}, args...), sock, &stdout, &stderr); code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	var got struct{ RPCError string }
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil || !strings.Contains(got.RPCError, "state.db is closed") {
		t.Errorf("printed %q, %v; want the RPC's error", stdout.String(), err)
	}
}

func TestUnprepareNotAnswered(t *testing.T) {
	defer func(d time.Duration) { timeout = d }(timeout)
	timeout = 100 * time.Millisecond
	sock, p := serve(t, nil)
	p.stuck = true
	var stdout, stderr bytes.Buffer
	if code := cli(append([]string{"-unprepare"}, args...), sock, &stdout, &stderr); code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if !strings.Contains(stdout.String(), `"rpcError"`) || !strings.Contains(stdout.String(), "DeadlineExceeded") {
		t.Errorf("printed %q, want the RPC's DeadlineExceeded", stdout.String())
	}
}
