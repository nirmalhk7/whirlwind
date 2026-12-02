"""Check the packaged launcher from a disposable directory and PATH without Go."""

import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
from tempfile import TemporaryDirectory

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "scripts"))
from dashboard_pty_support import dashboard_pty


def check_install(archive, scratch):
    subprocess.run(["tar", "-xzf", archive, "-C", scratch], check=True)
    bundle = scratch / archive.name.removesuffix(".tar.gz")
    entry = bundle / "bin" / "whirlwind"
    for source_path in (".git", "go.mod", "cmd"):
        assert not (bundle / source_path).exists(), f"unexpected source path {source_path}"
    tools = scratch / "tools"
    home = scratch / "home"
    data = scratch / "state"
    for directory in (tools, home):
        directory.mkdir()
    for program in ("node", "git", "ps"):
        executable = shutil.which(program)
        assert executable, f"{program} is required for archive acceptance"
        (tools / program).symlink_to(executable)
    env = {
        "PATH": str(tools),
        "HOME": str(home),
        "TERM": "xterm-256color",
        "GIT_CONFIG_NOSYSTEM": "1",
        "GIT_OPTIONAL_LOCKS": "0",
        "WHIRLWIND_DATA_DIR": str(data),
        "WHIRLWIND_SETTINGS_FILE": str(scratch / "settings.yaml"),
    }
    assert shutil.which("go", path=env["PATH"]) is None

    def run(*args, expected=0, stdin=None):
        result = subprocess.run(
            args, cwd=scratch, env=env, text=True, capture_output=True, timeout=45, input=stdin
        )
        assert result.returncode == expected, (
            f"{args} exited {result.returncode}, expected {expected}\n"
            f"{result.stdout}{result.stderr}"
        )
        return result.stdout, result.stderr

    evidence = scratch / "coding-evidence.json"
    evidence_input = '{"version":1,"attempts":[]}\n'
    evidence.write_text(evidence_input, encoding="utf-8")
    file_output, file_error = run(entry, "eval", "coding-efficiency", evidence.name)
    stdin_output, stdin_error = run(entry, "eval", "coding-efficiency", "-", stdin=evidence_input)
    report = json.loads(file_output)
    assert report["attempts"] == [] and report["summary"]["attempts"] == 0
    assert json.loads(stdin_output) == report and not (file_error or stdin_error)
    assert evidence.read_text(encoding="utf-8") == evidence_input and not data.exists()
    print("PASS bundled Coding efficiency evaluator read a file and stdin without Go", flush=True)

    project = scratch / "release-project"
    project.mkdir()

    def git(*args):
        return run("git", "-C", project, *args)[0].strip()

    git("init", "--quiet", "--template=")
    manifest = project / "package.json"
    manifest.write_text('{"scripts":{"test":"touch SHOULD_NOT_RUN"}}\n', encoding="utf-8")
    (project / "test.js").touch()
    git("add", ".")
    git(
        "-c",
        "user.name=Release Check",
        "-c",
        "user.email=release@example.invalid",
        "commit",
        "-qm",
        "fixture",
    )
    commit = git("rev-parse", "HEAD")
    tree = git("rev-parse", "HEAD^{tree}")
    index = (project / ".git" / "index").read_bytes()
    checked_in_manifest = manifest.read_bytes()
    report = json.loads(run(entry, "onboard", "--json", project.name)[0])
    assert report["mode"] == "inspect" and "smoke" not in report
    assert report["repository"]["commit"] == commit and report["repository"]["tree"] == tree
    assert any(candidate["kind"] == "test" for candidate in report["repository"]["candidates"])
    assert not (project / "SHOULD_NOT_RUN").exists() and not data.exists()
    assert git("status", "--porcelain") == "" and git("rev-parse", "HEAD") == commit
    assert (project / ".git" / "index").read_bytes() == index
    assert manifest.read_bytes() == checked_in_manifest
    print("PASS read-only onboarding inspected the committed project without Go", flush=True)

    doctor = run(entry, "doctor")[0]
    assert "OK Bundled Whirlwind commands" in doctor and "OK Selected settings" in doctor
    assert "UNCHECKED Supervisor readiness" in doctor
    assert "UNCHECKED Native execution readiness" in doctor
    verifier_error = run(bundle / "whirlwind-verify", expected=1, stdin="{}")[1]
    assert "verification" in verifier_error.lower()
    onboard = bundle / "whirlwind-onboard"
    mode = onboard.stat().st_mode
    onboard.chmod(0o600)
    try:
        error = run(entry, "onboard", "--json", project.name, expected=1)[1]
        assert "whirlwind-onboard is missing or not executable" in error
    finally:
        onboard.chmod(mode)
    print("PASS doctor, bundled verifier entry point and damaged-archive diagnostic", flush=True)
    if sys.platform == "linux":
        _, refused = run(
            "node",
            bundle / "bridges" / "nono" / "launch.mjs",
            json.dumps({"cwd": str(project), "read_only": True}),
            "--",
            "/usr/bin/true",
            expected=1,
        )
        assert "Execution requires macOS; inspection remains available" in refused
        print("PASS bundled native launcher refused execution on Linux", flush=True)

    Path(env["WHIRLWIND_SETTINGS_FILE"]).write_text(
        json.dumps(
            {
                "version": 1,
                "projects": [str(project)],
                "providers": [],
                "agents": {},
                "workers": {"stopped": True, "ideation": {"on_registration": False}},
            }
        ),
        encoding="utf-8",
    )
    registration = data / "control" / "supervisor.json"

    def open_dashboard():
        dashboard_pty(env, entry=entry, cwd=scratch, project_marker=project.name.encode())

    assert "supervisor: stopped" in run(entry, "status", expected=1)[0]
    try:
        assert "supervisor started" in run(entry, "start")[0]
        first = registration.read_bytes()
        assert "supervisor: running" in run(entry, "status")[0]
        assert "already running" in run(entry, "start")[0]
        open_dashboard()
        open_dashboard()
        assert "supervisor: running" in run(entry, "status")[0]
        assert registration.read_bytes() == first
        run(entry, "logs")
        run(entry, "state", "storage")
        run(entry, "restart")
        assert registration.read_bytes() != first
        open_dashboard()
        assert "supervisor: running" in run(entry, "status")[0]
    except Exception:
        log = data / "whirlwind-supervisor.log"
        if log.is_file():
            print("\n".join(log.read_text(errors="replace").splitlines()[-12:]), file=sys.stderr)
        raise
    finally:
        run(entry, "stop")
    assert "supervisor: stopped" in run(entry, "status", expected=1)[0]
    assert not registration.exists()
    print("PASS start, dashboard reconnect, status, logs, state storage, restart and stop")


if __name__ == "__main__":
    with TemporaryDirectory(prefix="whirlwind-release-") as directory:
        check_install(Path(sys.argv[1]).resolve(), Path(directory).resolve())
