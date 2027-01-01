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

from idle import HEADER, evaluate


class TestIdle(unittest.TestCase):
    def test_boundary(self):
        r = dict(zip(HEADER, ["gap", 1200, 100, 50, 50, 10, 0, 3, 2]))
        v = evaluate([r], [0, 600, 1101, 1200], 1)
        self.assertEqual([x["net_saved_milli_nano"] for x in v], [5000, -1000, -6000, -1000])
        self.assertEqual([x["misses"] for x in v], [1, 1, 1, 0])
        self.assertEqual([x["overlaps"] for x in v], [0, 0, 1, 0])
        self.assertRaises(ValueError, evaluate, [r, r], [0], 0)
        for x in ("NaN", -1, "", 0.11):
            self.assertRaises(ValueError, evaluate, [dict(r, warm_rate=x)], [0], 0)
        self.assertLess(evaluate([dict(r, warm_rate=0)], [0], 0)[0]["net_saved_milli_nano"], 0)


if __name__ == "__main__":
    unittest.main()
