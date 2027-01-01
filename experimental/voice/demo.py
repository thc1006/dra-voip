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

"""Call voice-gateway with voice-worker over loopback, in shadow mode and live."""
import argparse
import contextlib
import json
import signal
import socket
import struct
import subprocess
import sys
import time
import urllib.request
from pathlib import Path


def require(ok, message):
    if not ok:
        raise RuntimeError(message)


@contextlib.contextmanager
def process(*args):
    with subprocess.Popen(args, stdout=subprocess.PIPE, text=True, env={}) as proc:
        try:
            yield proc
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=3)
                except subprocess.TimeoutExpired:
                    proc.kill()


def bind(kind=socket.SOCK_DGRAM):
    s = socket.socket(socket.AF_INET, kind)
    s.bind(("127.0.0.1", 0))
    s.settimeout(2)
    return s


def loop(n):
    return f"127.0.0.1:{n}"


def msg(method, to, sip, proxy, seq, body=""):
    extra = "Content-Type: application/sdp\r\n" if body else ""
    return (f"{method} sip:9910@{loop(sip)} SIP/2.0\r\n"
            f"Via: SIP/2.0/UDP {loop(proxy)};branch=z9hG4bKtest{method}\r\n"
            "Max-Forwards: 69\r\n"
            f"From: <sip:lab@{loop(proxy)}>;tag=caller1\r\nTo: {to}\r\n"
            f"Contact: <sip:lab@{loop(proxy)}>\r\nCall-ID: local1\r\nCSeq: {seq} {method}\r\n"
            f"{extra}Content-Length: {len(body)}\r\n\r\n{body}").encode("ascii")


def run(binary, shadow):
    ip = "127.0.0.1"
    with bind() as proxy, bind() as peer, bind(socket.SOCK_STREAM) as temp:
        p, media, tcp = [s.getsockname()[1] for s in (proxy, peer, temp)]
        with bind() as s, bind() as r:
            sip, rtp = s.getsockname()[1], r.getsockname()[1]
        url = "http://" + loop(tcp)
        temp.close()
        with process(binary / "voice-worker", "-http", loop(tcp)) as worker:
            opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
            for _ in range(50):
                require(worker.poll() is None, "worker exited")
                try:
                    with opener.open(url + "/readyz", timeout=0.25) as resp:
                        if resp.status == 200:
                            break
                except OSError:
                    time.sleep(.02)
            else:
                raise RuntimeError("worker unavailable")
            cmd = [binary / "voice-gateway", "-sip", loop(sip), "-rtp", loop(rtp),
                   "-proxy", loop(p), "-port-min", str(media), "-port-max", str(media),
                   "-worker", url, "-limit", "15s", "-budget", "1s"]
            if not shadow:
                cmd.append("-live")
            with process(*cmd) as gateway:
                callee = f"<sip:9910@{loop(sip)}>"
                body = ("v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\n"
                        f"m=audio {media} RTP/AVP 0\r\na=rtpmap:0 PCMU/8000\r\n")
                proxy.settimeout(.25)
                for _ in range(12):
                    require(gateway.poll() is None, "gateway exited")
                    proxy.sendto(msg("INVITE", callee, sip, p, 1, body), (ip, sip))
                    try:
                        packet, source = proxy.recvfrom(8192)
                        break
                    except socket.timeout:
                        continue
                else:
                    raise RuntimeError("no SIP answer")
                answer = packet.decode("ascii")
                require(source == (ip, sip) and answer.startswith("SIP/2.0 200 OK") and
                        f"m=audio {rtp} RTP/AVP 0" in answer, "bad SIP answer")
                to = next(x[4:] for x in answer.splitlines() if x.lower().startswith("to: "))
                require(";tag=" in to, "missing tag")
                proxy.sendto(msg("ACK", to, sip, p, 1), (ip, sip))
                stamps = []
                if not shadow:
                    for i in range(30):
                        b, source = peer.recvfrom(2048)
                        stamps.append(time.monotonic_ns())
                        require(source == (ip, rtp) and len(b) == 172, "bad UDP source or length")
                        version, marker, seq, ts, ssrc = struct.unpack("!BBHII", b[:12])
                        if i == 0:
                            q, origin, stream = seq, ts, ssrc
                        require(version == 128 and marker == (128 if i == 0 else 0) and
                                seq == (q + i) % 65536 and ts == (origin + 160 * i) % 4294967296
                                and ssrc == stream and len(set(b[12:])) > 10, "unexpected RTP")
                peer.settimeout(1.25 if shadow else .1)
                try:
                    peer.recvfrom(2048)
                    raise RuntimeError("unexpected media")
                except socket.timeout:
                    pass
                proxy.settimeout(2)
                proxy.sendto(msg("BYE", to, sip, p, 2), (ip, sip))
                answer, source = proxy.recvfrom(8192)
                while b"1 INVITE" in answer:  # the answer to a repeated INVITE
                    answer, source = proxy.recvfrom(8192)
                require(source == (ip, sip) and b"2 BYE" in answer, "BYE was not acknowledged")
                require(gateway.wait(timeout=3) == 0, "gateway failure")
                events = [json.loads(line) for line in gateway.stdout]
                kinds = [x["Kind"] for x in events]
                require(kinds == ["open", "issue", "assigned", "queue", "intent-start",
                                  "shadow-start" if shadow else "start", "hangup"], kinds)
                return dict(mode="shadow" if shadow else "live", events=events,
                            packets=len(stamps), receive_offsets_ns=[t-stamps[0] for t in stamps])


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(1))  # by way of process()
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--bin", type=Path, required=True)
    binary = p.parse_args().bin.resolve()
    for shadow in (True, False):
        print(json.dumps(run(binary, shadow)), flush=True)
