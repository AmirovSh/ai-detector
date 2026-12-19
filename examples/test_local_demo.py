"""Check that the demo's Python PRF matches the detector's reference vectors."""
import json
import math
import unittest
from pathlib import Path

from local_demo import CONTEXT_WIDTH, MASK, uniform


class TestDemoPRF(unittest.TestCase):
    def test_reference_vectors(self):
        fixture = Path(__file__).resolve().parents[1] / "testdata/vllm-0.33.0.json"
        samples = json.loads(fixture.read_text(encoding="utf-8"))
        for sample in samples["cases"]:
            with self.subTest(sample=sample["name"]):
                context = (MASK,) * CONTEXT_WIDTH
                seen = set()
                score = 0.0
                for token in sample["tokens"]:
                    if context not in seen:
                        seen.add(context)
                        score -= math.log1p(-uniform(samples["key"], context, token))
                    context = (*context[1:], token)
                self.assertEqual(len(seen), sample["expected"]["num_scored_tokens"])
                self.assertAlmostEqual(score, sample["expected"]["score"], places=10)


if __name__ == "__main__":
    unittest.main()
