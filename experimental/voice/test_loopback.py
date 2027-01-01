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

import unittest

from loopback import LOUD, QUIET, RTP, check_stream, rtp, ulaw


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

    def test_wrap(self):
        packets = [RTP.pack(128, 0, s, t, 1) for s, t in ((65535, 2**32 - 160), (0, 0), (1, 160))]
        check_stream(packets, ())

    def test_ulaw(self):
        values = [int.from_bytes(ulaw(bytes([c])), "little", signed=True) for c in (0xFF, 0x7F, 0x80, 0x00, 0xFE)]
        self.assertEqual(values, [0, 0, 32124, -32124, 8])
        self.assertEqual(ulaw(QUIET), bytes(320))


if __name__ == "__main__":
    unittest.main()
