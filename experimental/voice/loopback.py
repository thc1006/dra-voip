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

"""Play the proxy, the caller and the relay of a voice-gateway over loopback."""
import json
import select
import socket
import struct
import subprocess
import time
import wave

from demo import bind, loop, msg, process, require

IP = "127.0.0.1"
FRAME_NS = 20_000_000
LOUD, QUIET = b"\x9f\x1f" * 80, b"\xff" * 160  # PCMU
RTP = struct.Struct("!BBHII")
SO_TIMESTAMPNS = 35  # Linux; the socket module has no name for it


def rtp(payloads, seq=0, ssrc=12345):
    """Return the packets of a talker, 20 ms each, from number seq on."""
    return [RTP.pack(128, 128 if i == seq else 0, i, 160 * i, ssrc) + p
            for i, p in enumerate(payloads, seq)]


def ulaw(b):
    """Return PCMU as PCM16."""
    out = bytearray()
    for code in b:
        code ^= 255
        v = ((132 + 8 * (code & 15)) << (code >> 4 & 7)) - 132
        out += (-v if code & 128 else v).to_bytes(2, "little", signed=True)
    return bytes(out)


def write_wav(path, payloads):
    with wave.open(str(path), "wb") as f:
        f.setparams((1, 2, 8000, 0, "NONE", None))
        f.writeframes(ulaw(b"".join(payloads)))


def check_stream(packets, starts):
    """Require one RTP stream without a gap, with a marker at the starts only."""
    prev = None
    for i, packet in enumerate(packets):
        version, marker, seq, ts, ssrc = RTP.unpack_from(packet)
        require(version == 128 and marker == (128 if i in starts else 0), f"packet {i}: bad marker or type")
        if prev:
            step = (ts - prev[1]) % 2**32
            require(seq == (prev[0] + 1) % 2**16 and ssrc == prev[2], f"packet {i}: gap or other source")
            require(160 <= step < 2**31 if i in starts else step == 160, f"packet {i}: timestamp steps by {step}")
        prev = seq, ts, ssrc


def grade(binary, out, packets, turns):
    """Have voice-receiver find each (tone, frames) of turns in packets, and
    return its report. The recording has no time between the turns."""
    plan, n = [], 0
    for tone, frames in turns:
        plan.append(dict(start=160 * n, end=160 * (n + frames), expect=tone, frames=frames))
        n += frames
    require(len(packets) == n, f"{len(packets)} packets, want {n}")
    check_stream(packets, [t["start"] // 160 for t in plan])
    (out / "plan.json").write_text(json.dumps(dict(turns=plan)))
    write_wav(out / "call.wav", [p[12:] for p in packets])
    graded = subprocess.run([binary / "voice-receiver", "-plan", out / "plan.json", "-wav", out / "call.wav"],
                            stdout=subprocess.PIPE, timeout=10)
    (out / "report.json").write_bytes(graded.stdout)
    require(graded.returncode == 0, "the receiver heard something else, see report.json")
    return json.loads(graded.stdout)


class Lab:
    """The addresses of one call, which outlive the gateway."""

    def __init__(self):
        self.proxy, self.relay = bind(), bind()
        self.relay.setsockopt(socket.SOL_SOCKET, SO_TIMESTAMPNS, 1)
        with bind() as s, bind() as r:
            self.sip, self.rtp = s.getsockname()[1], r.getsockname()[1]
        self.port, media = self.proxy.getsockname()[1], self.relay.getsockname()[1]
        self.flags = ["-sip", loop(self.sip), "-rtp", loop(self.rtp), "-proxy", loop(self.port),
                      "-port-min", str(media), "-port-max", str(media), "-limit", "30s"]
        body = ("v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\n"
                f"m=audio {media} RTP/AVP 0\r\na=rtpmap:0 PCMU/8000\r\n")
        self.callee = f"<sip:9910@{loop(self.sip)}>"
        self.invite = self.message("INVITE", self.callee, 1, body)
        self.packets = []  # (kernel's receive time in ns, RTP packet)
        self.read = []  # when receive got each, in ns

    def __enter__(self):
        return self

    def __exit__(self, *_):
        self.proxy.close()
        self.relay.close()

    def gateway(self, binary, *flags):
        return process(binary / "voice-gateway", *self.flags, *flags)

    def message(self, method, to, seq, body=""):
        return msg(method, to, self.sip, self.port, seq, body)

    def request(self, packet, tries=1):
        """Send a request and return its status and the To header of the response."""
        cseq = next(x for x in packet.decode("ascii").splitlines() if x.startswith("CSeq: "))
        self.proxy.settimeout(2 / tries + .2)
        for _ in range(tries):
            self.proxy.sendto(packet, (IP, self.sip))
            try:
                while True:
                    lines = self.proxy.recvfrom(8192)[0].decode("ascii").splitlines()
                    if cseq in lines:
                        return lines[0].split()[1], next(x[4:] for x in lines if x.startswith("To: "))
            except socket.timeout:
                pass
        raise RuntimeError(f"no response to {cseq}")

    def call(self, status="200"):
        """Send the INVITE until the gateway is up, and the ACK."""
        got, to = self.request(self.invite, tries=12)
        require(got == status, f"INVITE got {got}, want {status}")
        self.proxy.sendto(self.message("ACK", to, 1), (IP, self.sip))
        return to

    def bye(self, to, gateway):
        """Hang up and return the events of the gateway."""
        require(self.request(self.message("BYE", to, 2))[0] == "200", "BYE was not taken")
        require(gateway.wait(timeout=3) == 0, "gateway failed")
        return [json.loads(line) for line in gateway.stdout]

    def speak(self, packet):
        self.relay.sendto(packet, (IP, self.rtp))

    def receive(self, timeout=2.0):
        """Add the next RTP packet, or return False if none comes in time."""
        if not select.select([self.relay], [], [], max(timeout, 0))[0]:
            return False
        data, control, _, source = self.relay.recvmsg(2048, 64)
        self.read.append(time.time_ns())
        require(source == (IP, self.rtp) and len(data) == 172, "RTP from elsewhere or of another length")
        stamp = next(d for level, kind, d in control if (level, kind) == (socket.SOL_SOCKET, SO_TIMESTAMPNS))
        seconds, ns = struct.unpack("qq", stamp)
        self.packets.append((seconds * 10**9 + ns, data))
        return True

    def reply(self, frames=30):
        for i in range(frames):
            require(self.receive(), f"only {i} of {frames} packets")

    def silent(self, seconds):
        require(not self.receive(seconds), "RTP where there should be none")
