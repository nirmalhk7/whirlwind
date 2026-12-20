#!/usr/bin/env python3
"""Run the Basera fixture and Whirlwind's portable workflow acceptance checks."""

import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile


REPO = Path(__file__).resolve().parent.parent
BASERA = "https://github.com/nirmalhk7/basera.git"
BASERA_REVISION = "a9f613f72d2e62c0f586fd89d51388520b239633"


def run(args, env, *, cwd=REPO, capture=False):
    return subprocess.run(
        args, cwd=cwd, env=env, check=True, text=True, capture_output=capture
    ).stdout


def git(env, repo, *args):
    return run(["git", *args], env, cwd=repo, capture=True).strip()


def run_go_tests(env, package, timeout, tests):
    # go test exits successfully when -run matches nothing or tests skip.
    # Check the receipt for each expected test so coverage cannot silently disappear.
    args = [
        "go",
        "test",
        "-mod=readonly",
        "-race",
        "-count=1",
        "-json",
        f"-timeout={timeout}",
        package,
        "-run",
        "^Test(" + "|".join(tests) + ")$",
    ]
    passed = set()
    with subprocess.Popen(args, cwd=REPO, env=env, stdout=subprocess.PIPE, text=True) as proc:
        for line in proc.stdout:
            event = json.loads(line)
            if event["Action"] in ("output", "build-output"):
                print(event["Output"], end="", flush=True)
            elif event["Action"] == "pass" and "Test" in event:
                passed.add(event["Test"])
        if proc.wait():
            raise subprocess.CalledProcessError(proc.returncode, args)
    if missing := {"Test" + name for name in tests} - passed:
        raise AssertionError(f"{package} did not pass all selected tests: {sorted(missing)}")


def check_readme(env, repo, base):
    readme = repo / "README.md"
    initial = readme.read_bytes()
    marker = b"Local documentation smoke check."
    for trailing in (b" ", b""):
        readme.write_bytes(initial + b"\n\n" + marker + trailing + b"\n")
        result = subprocess.run(
            ["git", "diff", "--check", base, "--", "README.md"],
            cwd=repo,
            env=env,
            check=False,
            text=True,
            capture_output=True,
        )
        if trailing:
            if not result.returncode or "trailing whitespace" not in result.stdout:
                raise AssertionError(f"expected README whitespace failure: {result}")
            print(result.stdout.strip(), flush=True)
        elif result.returncode:
            raise AssertionError(f"expected repaired README to pass: {result}")
    if git(env, repo, "diff", "--name-only", base) != "README.md":
        raise AssertionError("the static-check fixture changed paths outside README.md")
    readme.write_bytes(initial)


def main():
    if len(sys.argv) > 2:
        sys.exit("usage: python3 scripts/basera-smoke.py [local Basera checkout]")
    source = Path(sys.argv[1]).resolve() if len(sys.argv) == 2 else None
    # Unix sockets have a small path limit, especially on macOS.
    with tempfile.TemporaryDirectory(prefix="ww-basera-", dir="/tmp") as directory:
        scratch = Path(directory)
        home, checkout = scratch / "home", scratch / "basera"
        home.mkdir(mode=0o700)
        env = {
            "PATH": os.environ["PATH"],
            "GOCACHE": os.environ.get("GOCACHE", str(scratch / "go-build")),
            "GOMODCACHE": os.environ.get("GOMODCACHE", str(scratch / "go-mod")),
            "GOTOOLCHAIN": "local",
            "HOME": str(home),
            "TMPDIR": str(scratch),
            "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_CONFIG_GLOBAL": os.devnull,
            "GIT_TERMINAL_PROMPT": "0",
            "PYTHONDONTWRITEBYTECODE": "1",
            "WHIRLWIND_TEST_SEEDED_PTY": "1",
        }
        if not shutil.which("go", path=env["PATH"]):
            sys.exit("the Go toolchain from go.mod must be on PATH")
        clone_env = env.copy()
        for name in ("HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY"):
            for key in (name, name.lower()):
                if key in os.environ:
                    clone_env[key] = os.environ[key]
        if source is None:
            checkout.mkdir(mode=0o700)
            git(env, checkout, "init", "--quiet", "--template=")
            git(
                clone_env,
                checkout,
                "fetch",
                "--quiet",
                "--no-tags",
                "--depth=1",
                BASERA,
                BASERA_REVISION,
            )
            git(env, checkout, "checkout", "--quiet", "--detach", "FETCH_HEAD")
        else:
            git(
                env,
                scratch,
                "clone",
                "--quiet",
                "--no-local",
                "--",
                str(source),
                str(checkout),
            )
            git(env, checkout, "remote", "remove", "origin")
        revision = git(env, checkout, "rev-parse", "HEAD")
        if source is None and revision != BASERA_REVISION:
            raise AssertionError(f"Basera fixture revision mismatch: {revision}")
        print(
            f"Whirlwind {git(env, REPO, 'rev-parse', 'HEAD')} | Basera {revision}",
            flush=True,
        )
        check_readme(env, checkout, revision)

        run([sys.executable, "scripts/dashboard-pty-acceptance.py", str(checkout)], env)
        run_go_tests(
            env,
            "./cmd/whirlwind",
            "5m",
            (
                "SeededHumanWorkflowThroughPTY",
                "RoleQueueHTTPThroughLauncher",
                "DashboardReadsCommittedSQLiteChangesWhileOpenThroughPTY",
                "ReadOnlyDashboardMouseThroughPTY",
                "AllRunsAndClickLogsThroughOfflinePTY",
            ),
        )
        run_go_tests(
            env,
            "./cmd/whirlwind-dashboard",
            "2m",
            (
                "DashboardDropsPartialSocketReadThenRejoinsSupervisor",
                "DashboardReadsOversizedSupervisorRecordReadOnlyThenRejoins",
            ),
        )
        if sys.platform.startswith("linux"):
            run(
                [
                    "node",
                    "--test",
                    "--test-name-pattern=^Linux launcher recovers a crashed supervisor and reaps only its registered worker$",
                    "scripts/whirlwind-cli.test.mjs",
                ],
                env,
            )
        env["WHIRLWIND_TEST_BASERA_CHECKOUT"] = str(checkout)
        run_go_tests(
            env,
            "./internal/workflow",
            "8m",
            (
                "BaseraSmokeIdeationUsesCommittedReadme",
                "ParityApprovedIdeaDispatchesRealMarkdownPlanner",
                "ReviewCorrectionSurvivesReopenedSQLite",
                "ExpiredWorkerLeaseFencesLateResultsForEveryRole",
                "FinalizationVerificationKeepsRecordedPrerequisiteFailure",
                "FinalizerRejectsFailedMandatoryStaticCheck",
                "LoadAcceptedReviewReportRequiresCompleteEvidence",
                "AcceptedCandidateCompletesAsExactLocalDelivery",
            ),
        )
        if (
            git(env, checkout, "status", "--porcelain")
            or git(env, checkout, "remote")
            or git(env, checkout, "rev-parse", "HEAD") != revision
        ):
            raise AssertionError("the Basera fixture changed its input checkout")
        print(
            "PASS: local fixtures and Basera static check. Live qualification is separate.",
            flush=True,
        )


if __name__ == "__main__":
    main()
