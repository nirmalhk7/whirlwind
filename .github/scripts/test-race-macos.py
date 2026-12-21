import importlib.util
from pathlib import Path
import re
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location(
    "race_macos", Path(__file__).with_name("race-macos.py")
)
race = importlib.util.module_from_spec(spec)
spec.loader.exec_module(race)


class RacePartitionTests(unittest.TestCase):
    def test_commands_cover_every_package_and_test_once(self):
        names = [
            "TestAlpha",
            "TestAlphaMore",
            "Testβ",
            "FuzzParser",
            "Example",
            "TestNew",
        ]
        discovered = [
            *reversed(names),
            "BenchmarkIgnored",
            "ok  \twhirlwind/internal/workflow\t0.006s",
        ]
        with patch.object(race, "list_lines", return_value=discovered):
            commands = [race.test_command(str(i)) for i in range(race.SHARDS)]
        for name in names:
            self.assertEqual(sum(bool(re.search(cmd[-2], name)) for cmd in commands), 1)
        for name in ("TestAlph", "TestAlphaMoreStill", "BenchmarkIgnored"):
            self.assertFalse(any(re.search(cmd[-2], name) for cmd in commands))
        for cmd in commands:
            self.assertEqual(cmd[: len(race.GO_TEST)], race.GO_TEST)
            self.assertEqual(cmd[-1], race.WORKFLOW)

        other = "whirlwind/cmd/app"
        with patch.object(race, "list_lines", return_value=[other, race.WORKFLOW]):
            self.assertEqual(race.test_command("packages"), race.GO_TEST + [other])

    def test_partition_is_deterministic_and_invalid_discovery_fails(self):
        names = ["TestC", "TestD", "TestB", "TestA"]
        self.assertEqual(race.workflow_shards(names), race.workflow_shards(names[::-1]))
        for lines in ([], ["TestA"] * 4, [*names, "unexpected output"]):
            with self.assertRaises(ValueError):
                race.workflow_shards(lines)
        with patch.object(race, "list_lines", return_value=["whirlwind/cmd/app"]):
            with self.assertRaises(ValueError):
                race.test_command("packages")
        with self.assertRaises(ValueError):
            race.test_command(str(race.SHARDS))

    def test_matrix_matches_runner(self):
        workflow = Path(__file__).parents[1] / "workflows/release.yml"
        expected = ", ".join(["packages", *(str(i) for i in range(race.SHARDS))])
        self.assertIn(f"partition: [{expected}]", workflow.read_text())


if __name__ == "__main__":
    unittest.main()
