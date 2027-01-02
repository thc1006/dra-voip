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

import json
import socket
import tempfile
import unittest
from pathlib import Path

from loopback import IP, LOUD, QUIET, RTP, Lab, check_stream, grade, rtp, ulaw


class TestLoopback(unittest.TestCase):
    def test_check_stream(self):
        good = rtp([LOUD] * 3, seq=7)
        check_stream(good, (0,))
        other = rtp([LOUD] * 3, seq=8, ssrc=2)
        late = [good[0], RTP.pack(128, 0, 8, 160 * 9, 12345) + LOUD]
        for name, packets, starts in (
                ("gap", [good[0], good[2]], (0,)), ("repeat", [good[0], good[1], good[1]], (0,)),
                ("order", [good[0], good[2], good[1]], (0,)), ("source", [good[0], other[1]], (0,)),
                ("timestamp", late, (0,)), ("marker", good, ()), ("no marker", good, (0, 2))):
            with self.subTest(name), self.assertRaises(RuntimeError):
                check_stream(packets, starts)

    def test_grade(self):
        packets = rtp([LOUD] * 2, seq=0) + [RTP.pack(128, 128, 2, 320, 12345) + QUIET]
        turns = [("odd", 2), ("even", 1)]
        with tempfile.TemporaryDirectory() as root:
            root = Path(root)
            receiver = root/"voice-receiver"
            receiver.write_text("#!/bin/sh\necho '{}'\n")
            receiver.chmod(0o700)
            self.assertEqual(grade(root, root, packets, turns), {})
            self.assertEqual(json.loads((root/"plan.json").read_text())["turns"],
                             [dict(start=0, end=320, expect="odd", frames=2), dict(start=320, end=480, expect="even", frames=1)])
            with self.assertRaisesRegex(RuntimeError, "2 packets, want 3"):
                grade(root, root, packets[:2], turns)
            receiver.write_text("#!/bin/sh\nexit 1\n")
            with self.assertRaisesRegex(RuntimeError, "heard something else"):
                grade(root, root, packets, turns)

    def test_wrap(self):
        packets = [RTP.pack(128, 0, s, t, 1) for s, t in ((65535, 2**32 - 160), (0, 0), (1, 160))]
        check_stream(packets, ())

    def test_receive_keeps_bad_packet(self):
        with Lab() as lab, socket.socket(type=socket.SOCK_DGRAM) as gateway:
            gateway.bind((IP, lab.rtp))
            for name, sender, packet in (("source", lab.proxy, rtp([LOUD])[0]), ("length", gateway, b"bad")):
                with self.subTest(name):
                    lab.packets.clear()
                    sender.sendto(packet, lab.relay.getsockname())
                    with self.assertRaisesRegex(RuntimeError, "RTP from elsewhere"):
                        lab.receive()
                    self.assertEqual([p for _, p in lab.packets], [packet])

    def test_ulaw(self):
        values = [int.from_bytes(ulaw(bytes([c])), "little", signed=True) for c in (0xFF, 0x7F, 0x80, 0x00, 0xFE)]
        self.assertEqual(values, [0, 0, 32124, -32124, 8])
        self.assertEqual(ulaw(QUIET), bytes(320))


if __name__ == "__main__":
    unittest.main()
