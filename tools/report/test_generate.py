"""Run: python3 -m unittest discover tools/report"""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import generate  # noqa: E402

SAMPLE = """# comment
downstreams:
- id: gts
  name: 綠野遊蹤
  url: https://example.com/
  user_agents:
  - Green Tracks
- id: carto
  name: "Cartograph: Maps"
  user_agents:
  - 'it''s/'
  - cartograph # trailing comment
- id: site
  name: Site
  user_agents: # none yet
  referers:
  - www.example.com
"""


class ParseDownstreams(unittest.TestCase):
    def test_reads_entries(self):
        self.assertEqual(generate.parse_downstreams(SAMPLE), [
            {"id": "gts", "name": "綠野遊蹤", "url": "https://example.com/", "user_agents": ["Green Tracks"]},
            {"id": "carto", "name": "Cartograph: Maps", "user_agents": ["it's/", "cartograph"]},
            {"id": "site", "name": "Site", "user_agents": [], "referers": ["www.example.com"]},
        ])

    def test_indented_list(self):
        text = "downstreams:\n  - id: a\n    name: A\n    user_agents:\n      - a/\n  - id: b\n    name: B\n"
        self.assertEqual(generate.parse_downstreams(text), [
            {"id": "a", "name": "A", "user_agents": ["a/"]},
            {"id": "b", "name": "B"},
        ])

    def test_unsupported_yaml_stops(self):
        for text in [
            "downstreams:\n- id: a\n  user_agents: [a/]\n",
            "downstreams:\n- id: a\n  name: |\n    A\n",
            "downstreams:\n- id: a\n  name: &x A\n",
            "downstreams:\n- id: a\n  name: 'A\n",
            "downstreams:\n- id: a\n  name: A\n  - stray/\n",
            "other:\n  key: value\n",
            "downstreams:\n- id: a\n  name: A\n  owner:\n    name: B\n",
            "downstreams:\n- id: a\n  user_agents:\n  - prefix: a/\n",
        ]:
            with self.subTest(text=text), self.assertRaises(ValueError):
                generate.parse_downstreams(text)


REQUIRED = [{"id": i, "name": i} for i in sorted(generate.SQL_USED_IDS)]


class CheckDownstreams(unittest.TestCase):
    def test_accepts_registry_entries(self):
        entries = [e for e in generate.parse_downstreams(SAMPLE) if e["id"] not in ("carto", "gts")] + REQUIRED
        self.assertEqual(generate.check_downstreams(entries), entries)

    def test_rejects_missing_ids_sql_relies_on(self):
        with self.assertRaises(ValueError):
            generate.check_downstreams([e for e in REQUIRED if e["id"] != "gts"])

    def test_rejects_sql_categories(self):
        for id_ in ["garmin", "other", "undisclosed_x"]:
            with self.subTest(id=id_), self.assertRaises(ValueError):
                generate.check_downstreams([{"id": id_, "name": "X"}] + REQUIRED)

    def test_rejects_prefixes_sql_matches_first(self):
        for ua in ["TaiwanTopo/", "TaiwanTopo/2", "qtvtm", "okhttp/4"]:
            with self.subTest(ua=ua), self.assertRaises(ValueError):
                generate.check_downstreams([{"id": "x", "name": "X", "user_agents": [ua]}] + REQUIRED)


    def test_rejects_user_agents_not_a_list(self):
        for uas in ["Bar/", [1], [""]]:
            with self.subTest(uas=uas), self.assertRaises(ValueError):
                generate.check_downstreams([{"id": "x", "name": "X", "user_agents": uas}] + REQUIRED)

    def test_rejects_repeated_id(self):
        with self.assertRaises(ValueError):
            generate.check_downstreams(REQUIRED + [{"id": "gts", "name": "G"}])


if __name__ == "__main__":
    unittest.main()
