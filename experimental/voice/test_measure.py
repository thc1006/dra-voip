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

from loopback import FRAME_NS, LOUD, rtp
from measure import interrupt_times, jitter, summary, unix_ns


class TestMeasure(unittest.TestCase):
    def test_summary(self):
        self.assertEqual(summary([3, 1, 2]), dict(n=3, min=1, p50=2, p95=3, max=3))
        self.assertEqual(summary(range(1, 101)), dict(n=100, min=1, p50=50, p95=95, max=100))
        self.assertEqual(summary([7]), dict(n=1, min=7, p50=7, p95=7, max=7))

    def test_jitter(self):
        packets = list(enumerate(rtp([LOUD] * 4)))
        self.assertEqual(jitter([(i * FRAME_NS, p) for i, p in packets]), 0)
        late = [(i * FRAME_NS + (16_000_000 if i == 2 else 0), p) for i, p in packets]
        self.assertAlmostEqual(jitter(late), 1 + 15 / 16)

    def test_interrupt_times(self):
        sent = [100 + 20 * i for i in range(13)]
        packets = [(t * 10**6, b"") for t in (80, 100, 120, 139, 345)]
        read = [t * 10**6 for t in (81, 101, 121, 341, 346)]
        self.assertEqual(interrupt_times(packets, read, [t * 10**6 for t in sent], 141 * 10**6, 4),
                         dict(first_loud_to_last_old=39, last_loud_to_last_old=-1, last_loud_to_first_new=205,
                              last_quiet_to_first_new=5, last_loud_to_interrupt=1, interrupt_to_last_old=-2,
                              interrupt_to_last_old_read=200))

    def test_unix_ns(self):
        for at, ns in (("1970-01-02T00:00:01.000000002Z", 2), ("1970-01-02T00:00:01.5Z", 500_000_000), ("1970-01-02T00:00:01Z", 0)):
            self.assertEqual(unix_ns(at), 86401 * 10**9 + ns)


if __name__ == "__main__":
    unittest.main()
