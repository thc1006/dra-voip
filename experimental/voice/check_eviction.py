# Copyright The DRA VoIP Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

"""Check over loopback that a voice-worker refuses a turn whose body comes
after an eviction, also once the worker was resumed."""
import argparse
import contextlib
import http.client
import json
import signal
import socket
import sys
import time
from pathlib import Path

from demo import bind, loop, process, require

TURN = b'{"session":"a","epoch":1,"turn":1,"request":"r","text":"hello"}'


def address():
    """Return a loopback address that was free a moment ago."""
    with bind(socket.SOCK_STREAM) as s:
        return loop(s.getsockname()[1])


def fetch(conn, path, method="GET"):
    conn.request(method, path)
    res = conn.getresponse()
    body = res.read()
    require(res.status == 200, f"{method} {path} got {res.status}")
    return json.loads(body)


def get(addr, path, method="GET"):
    with contextlib.closing(http.client.HTTPConnection(addr, timeout=2)) as conn:
        return fetch(conn, path, method)


@contextlib.contextmanager
def worker(binary, addr):
    """Run a voice-worker at addr and yield its process and instance ID."""
    with process(binary / "voice-worker", "-http", addr, "-eviction") as proc:
        try:
            for _ in range(100):
                require(proc.poll() is None, "worker exited")
                try:
                    first = get(addr, "/instance")
                    break
                except ConnectionRefusedError:
                    time.sleep(.02)
            else:
                raise RuntimeError("worker unavailable")
            require(first["requests"] == 1, "another client has asked the worker")
            yield proc, first["instance"]
        finally:
            proc.kill()  # with -eviction it goes on after a SIGTERM


def evict(proc, addr):
    """Send SIGTERM and wait until the worker reports it."""
    proc.terminate()
    for _ in range(100):
        require(proc.poll() is None, "worker exited on SIGTERM")
        try:
            if get(addr, "/eviction")["evicted"]:
                return
        except ConnectionError:
            pass  # the next poll tells whether it exited
        time.sleep(.02)
    raise RuntimeError("worker reports no eviction")


def cross(binary, resume):
    """Return the worker's answer to a turn whose body it gets after an eviction."""
    addr = address()
    with worker(binary, addr) as (proc, _), contextlib.closing(http.client.HTTPConnection(addr, timeout=2)) as conn:
        conn.putrequest("POST", "/turn")
        conn.putheader("Content-Length", str(len(TURN)))
        conn.putheader("Expect", "100-continue")
        conn.endheaders()
        with conn.sock.makefile("rb") as reader:
            # net/http sends this when the handler begins to read the body.
            require(reader.readline() == b"HTTP/1.1 100 Continue\r\n" and reader.readline() == b"\r\n", "no 100 Continue")
        evict(proc, addr)
        if resume:
            require(get(addr, "/eviction", "POST") == {"evicted": False}, "worker did not resume")
        conn.send(TURN)
        res = conn.getresponse()
        answer = res.status, res.read().decode()
        if resume:
            conn.request("POST", "/turn", TURN)
            require(conn.getresponse().status == 200, "resumed worker refuses a new turn")
        return answer


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(1))  # by way of worker()
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--bin", type=Path, required=True)
    binary = p.parse_args().bin.resolve()
    got = {name: cross(binary, resume) for name, resume in (("evicted", False), ("resumed", True))}
    print(json.dumps(got))
    require(all(answer == (503, "evicted during the turn\n") for answer in got.values()), "a turn outlived an eviction")
