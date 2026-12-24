from demo import trace
import unittest

class TestTrace(unittest.TestCase):
    def test_spike(self):
        self.assertFalse(any(flag for _,_,flag in trace([0,1,5,1,0])))
    def test_drift(self):
        self.assertEqual([i for i,_,a in trace([0,1,4,5,6]) if a],[5])
    def test_reset(self):
        self.assertFalse(any(flag for _,_,flag in trace([4,5,3,5,6])))
