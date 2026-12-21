"""Split the slow workflow package without maintaining a list of test names."""

import re
import subprocess
import sys

GO_TEST = ["go", "test", "-mod=readonly", "-race", "-count=1", "-timeout=25m"]
WORKFLOW = "whirlwind/internal/workflow"
SHARDS = 4


def list_lines(command):
    return subprocess.check_output(command, text=True).splitlines()


def workflow_shards(lines):
    names = []
    for line in lines:
        if not line.strip() or line.startswith(("ok  \t", "?   \t")):
            continue
        if not re.fullmatch(r"(?:Test|Fuzz|Example|Benchmark)\w*", line):
            raise ValueError(f"Unexpected go test -list output: {line!r}")
        if not line.startswith("Benchmark"):
            names.append(line)
    if len(names) != len(set(names)) or len(names) < SHARDS:
        raise ValueError("Workflow test discovery returned duplicate or too few tests")
    # Interleave names to spread related test families throughout the matrix.
    names.sort()
    return [names[i::SHARDS] for i in range(SHARDS)]


def test_command(partition):
    if partition == "packages":
        packages = list_lines(["go", "list", "-mod=readonly", "./..."])
        if WORKFLOW not in packages or len(packages) < 2:
            raise ValueError("Could not partition the complete Go package list")
        return GO_TEST + [package for package in packages if package != WORKFLOW]

    if partition not in [str(i) for i in range(SHARDS)]:
        raise ValueError(f"Unknown race partition: {partition!r}")
    names = workflow_shards(list_lines(GO_TEST + ["-list", ".", WORKFLOW]))[int(partition)]
    print(f"Running {len(names)} workflow tests, examples, and fuzz seeds", flush=True)
    return GO_TEST + ["-run", "^(" + "|".join(names) + ")$", WORKFLOW]


if __name__ == "__main__":
    subprocess.run(test_command(sys.argv[1]), check=True)
