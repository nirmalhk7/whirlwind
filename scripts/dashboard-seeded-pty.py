"""Drive the shipped dashboard through two PTYs with seeded supervisor state."""

import json
import os
import re
from pathlib import Path
import shutil
import subprocess
import sys
import time

from dashboard_pty_support import PTYSession

ENTER = b"\r"
ESCAPE = b"\x1b"
DOWN = b"\x1bOB"
F6 = b"\x1b[17~"
TIMEOUT = 12
TERMINAL_COLUMNS = 150


def checked_wait(session, predicate, description):
    deadline = time.monotonic() + TIMEOUT
    while not predicate():
        if time.monotonic() >= deadline or not session.read_available(0.05):
            raise AssertionError(f"waiting for {description}:\n{terminal_text(session.output)}")


TERMINAL_TOKEN = re.compile(
    r"\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b\[[0-?]*[ -/]*[@-~]|"
    r"\x1b[()][A-Za-z0-9]|\x1b[@-_]|[\r\n\b]|[^\x00-\x1f\x7f]+"
)


def terminal_text(output):
    """Reconstruct visible text from tcell's positioned redraws."""
    rows, columns = 32, TERMINAL_COLUMNS
    screen = [[" "] * columns for _ in range(rows)]
    row, col = 0, 0
    for token in TERMINAL_TOKEN.findall(output.decode("utf-8", errors="replace")):
        if token.startswith("\x1b["):
            params, action = token[2:-1], token[-1]
            if action in "Hf":
                coords = params.split(";")
                row = int(coords[0] or "1") - 1
                col = (int(coords[1] or "1") if len(coords) > 1 else 1) - 1
            elif token in ("\x1b[2J", "\x1b[?1049h", "\x1b[?1049l"):
                screen = [[" "] * columns for _ in range(rows)]
            elif action == "K" and 0 <= row < rows:
                screen[row][col:] = [" "] * (columns - col)
        elif token.startswith("\x1b"):
            continue
        elif token == "\r":
            col = 0
        elif token == "\n":
            row += 1
        elif token == "\b":
            col = max(0, col - 1)
        else:
            for char in token:
                if 0 <= row < rows and 0 <= col < columns:
                    screen[row][col] = char
                col += 1
    return "\n".join("".join(row) for row in screen)


def see(session, marker, start=0, *, raw=False):
    def rendered():
        if len(session.output) <= start:
            return False
        if raw:
            return marker in session.output[start:]
        return marker.decode("ascii") in terminal_text(session.output)

    checked_wait(session, rendered, marker)
    return len(session.output)


def send(session, keys):
    start = len(session.output)
    if os.write(session.master, keys) != len(keys):
        raise AssertionError(f"incomplete PTY key write: {keys!r}")
    return start


def step(session, keys, marker):
    see(session, marker, send(session, keys))


def requests(data):
    path = data / "requests.jsonl"
    if not path.exists():
        return []
    raw = path.read_bytes()
    # A concurrent append may still be completing the last record.
    return [json.loads(line) for line in raw.split(b"\n")[:-1]]


def decision(session, data, operation, count, keys, *, error=""):
    send(session, keys)

    def latest():
        hits = [entry for entry in requests(data) if entry["Request"]["operation"] == operation]
        return hits[count - 1] if len(hits) >= count else None

    checked_wait(session, latest, f"{operation} #{count}")
    observed = latest()["Error"]
    if observed != error:
        raise AssertionError(f"{operation}: expected error {error!r}, got {observed!r}")


def close_modal(session):
    # Escape is ambiguous with the start of an xterm control sequence. Wait
    # for the dashboard to redraw before sending input for the restored pane.
    send(session, ESCAPE)

    def restored_main():
        header = terminal_text(session.output).splitlines()[0]
        return "Projects" in header[:26] and "Inbox" in header[26:]

    checked_wait(session, restored_main, "restored dashboard panel headers")


def quit_session(session):
    if code := session.quit_and_wait():
        raise AssertionError(f"dashboard exited {code}: {bytes(session.output)[-7000:]!r}")


def idea(session):
    step(session, b"v", b"Saved idea and provenance")


def find_inbox_row(session, title, status=None):
    lines = terminal_text(session.output).splitlines()
    if "Inbox" not in lines[0] or "Projects" not in lines[0]:
        return None
    for index, line in enumerate(lines[1:]):
        # tcell can render a middle dot using the VT100 graphics character set.
        fields = line.replace(" o ", " · ")
        if title in fields and (status is None or f" · {status} · " in fields):
            return fields.index(title) + 1, index + 2
    return None


def inbox_row_click(session, title, status=None):
    def find():
        return find_inbox_row(session, title, status)

    def rendered():
        if find() is None:
            return False
        # A moved row can appear twice in a partially received redraw.
        offset = len(session.output)
        return session.read_available(0.15) and offset == len(session.output)

    checked_wait(session, rendered, f"Inbox row {title!r}")
    column, row = find()
    return f"\x1b[<0;{column};{row}M\x1b[<0;{column};{row}m".encode("ascii")


def select_plan(session, offset, title, *, expected_title=None, keep_open=False):
    step(session, b"t", b"Enter to inspect")
    if expected_title is not None:
        see(session, expected_title)
    step(session, b"\x1bOH" + DOWN * offset + ENTER, title)
    if not keep_open:
        close_modal(session)


def open_plan_review(session, objective):
    # The selected task can display the objective before the asynchronous
    # review dialog finishes loading. Wait for that dialog and its controls.
    step(session, b"r", b"Plan review")
    see(session, b"F6 focus")
    see(session, b"Request changes")
    see(session, objective)


def initial_session(session, data):
    see(session, b"Terminal Fixture")
    see(session, b"Draft export idea")
    if "Changes requested" in terminal_text(session.output):
        raise AssertionError("automatic reviewer handoff appeared in Inbox")
    (data / "block-snapshot").touch()
    try:
        checked_wait(
            session,
            lambda: (data / "block-snapshot-entered").exists(),
            "blocked background snapshot",
        )
        step(session, b"?", b"Keyboard instructions")
        if "Run ID (Projects)" in terminal_text(session.output):
            raise AssertionError("keyboard help offers manual ideation")
        close_modal(session)
    finally:
        (data / "block-snapshot-release").touch()
    send(session, b"i")
    see(session, b"fixture-fail")
    runs = terminal_text(session.output)
    if "Auto ideation" in runs or not re.search(r"(?m)^.ID [o·] failed\b", runs):
        raise AssertionError(f"registration-triggered run must use the ID label:\n{runs}")
    if not re.search(r"\d{4}-\d{2}-\d{2} \d{2}:\d{2} [o·] fixture-fail", runs):
        raise AssertionError(f"run details must show the timestamp before the run ID:\n{runs}")
    if any(run in runs for run in ("seeded-ideation", "fixture-no-ideas")):
        raise AssertionError("successful or no-ideas ideation is visible in Runs")
    send(session, b"\t\t")
    step(session, ENTER, b"Run error: fixture ideation failed")
    see(session, b"Trigger: project registration (automatic)")
    close_modal(session)
    start = send(session, DOWN + ENTER)
    see(session, b"Run logs", start, raw=True)
    see(session, b"run=cancel-attempt", start, raw=True)
    step(session, ESCAPE, b"returned from run logs")
    send(session, b"\t")
    checked_wait(
        session,
        lambda: any(
            "idea_draft_fixture" in line and "Draft export idea" in line
            for line in terminal_text(session.output).splitlines()
        ),
        "idea ID displayed on its Inbox row",
    )
    step(
        session,
        inbox_row_click(session, "Draft export idea", "draft"),
        b"Saved idea and provenance",
    )
    decision(
        session,
        data,
        "idea.update",
        1,
        b"STALE" + b"\t" * 4 + ENTER,
        error="version conflict",
    )
    see(session, b"version conflict")
    see(session, b"Draft advanced elsewhere")
    idea(session)
    see(session, b"Background update preserved")
    decision(session, data, "idea.update", 2, b"APPROVED" + b"\t" * 4 + ENTER)
    see(session, b"decision saved by supervisor")
    see(session, b"sandbox recovery status unverified")
    idea(session)
    decision(session, data, "idea.approve", 1, b"\t" * 5 + ENTER)
    checked_wait(
        session,
        lambda: find_inbox_row(session, "Draft advanced elsewhere", "approved") is not None,
        "draft approval reflected in Inbox",
    )
    step(
        session, inbox_row_click(session, "Active planning idea", "in_process"), b"Cancel planning"
    )
    decision(session, data, "planner.cancel", 1, b"\t" + ENTER)
    checked_wait(
        session,
        lambda: find_inbox_row(session, "Active planning idea", "error") is not None,
        "planning cancellation reflected in Inbox",
    )

    step(
        session,
        inbox_row_click(session, "Decline fixture proposal", "draft"),
        b"Saved idea and provenance",
    )
    step(session, b"\t" * 6 + ENTER, b"Reason")
    decision(session, data, "idea.archive", 1, b"Outside this smoke test\t" + ENTER)
    see(session, b"decision saved by supervisor")
    checked_wait(
        session,
        lambda: "Decline fixture proposal" not in terminal_text(session.output),
        "archived idea removed from Inbox",
    )

    see(session, b"Awaiting approval")
    step(
        session,
        inbox_row_click(session, "Verify fixture output", "Awaiting approval"),
        b"Plan review",
    )
    see(session, b"Request changes")
    see(session, b"Verify fixture output")
    see(session, b"whirlwind-plan-", send(session, F6 + b"v"), raw=True)
    decision(
        session,
        data,
        "plan.document.save",
        1,
        b":%s/Verify fixture output/Verify revised fixture output/g\r:wq\r",
    )
    see(session, b"decision saved by supervisor")
    see(session, b"sandbox recovery status unverified")
    select_plan(
        session, 1, b"State: plan_approval", expected_title=b"Verify revised fixture output"
    )
    open_plan_review(session, b"Verify revised fixture output")
    decision(session, data, "plan.review", 1, b"\t" + ENTER)
    checked_wait(
        session,
        lambda: find_inbox_row(session, "Verify revised fixture output", "in_coding") is not None,
        "approved plan still in Inbox with in_coding status",
    )
    checked_wait(
        session,
        lambda: find_inbox_row(session, "Inspect plan in review", "in_reviewing") is not None,
        "reviewing plan in Inbox with in_reviewing status",
    )

    # Open a saved clarification and leave without submitting a decision.
    select_plan(session, 2, b"Which fixture encoding?")
    step(session, b"c", b"Save answers")
    close_modal(session)
    quit_session(session)


def answer_fixture_question(session, data):
    step(session, b"c", b"Save answers")
    # The focused non-secret field opens Vim on Enter.
    see(session, b"whirlwind-answer-", send(session, ENTER), raw=True)
    # Save the exact fixture answer without Vim adding a final newline.
    step(session, b"iUTF-8" + ESCAPE + b":setlocal binary noeol\r:wq\r", b"Draft ready")
    decision(session, data, "question.answer", 1, b"\t\t" + ENTER)


def reopened_session(session, data):
    see(session, b"Terminal Fixture")
    send(session, b"\t\t\t")
    select_plan(session, 2, b"Which fixture encoding?")
    answer_fixture_question(session, data)
    step(
        session,
        inbox_row_click(session, "Inspect completed fixture", "complete"),
        b"Checkout command",
    )
    see(session, b"switch -- 'delivery/fixture'")
    see(session, b"Inspect completed fixture")
    see(session, b"State: complete")
    see(session, b"Recovery and budget at time of inspection")
    see(session, b"verification evidence (fixture-verification)")
    see(session, b"fixture-regression")
    # The delivery receipt and its reviewed diff are below the recovery and
    # verification details. Go to the end of the focused Task details pane.
    step(session, b"G", b"Reviewed local diff")
    for marker in (
        b"Local delivery",
        b"Stage: complete | branch: delivery/fixture | commit: delivered-fixture",
        b"Verification: fixture-verification",
        b"Review: fixture-review",
        b"Computed adherence: 90%",
        b"REQ-OPTIONAL",
        b"+expected fixture output",
    ):
        see(session, marker)
    close_modal(session)
    select_plan(session, 4, b"Reject fixture plan")
    open_plan_review(session, b"Reject fixture plan")
    decision(session, data, "plan.review", 2, b"\t" * 3 + ENTER)
    checked_wait(
        session,
        lambda: "Inbox" in terminal_text(session.output).splitlines()[0]
        and "Reject fixture plan" not in terminal_text(session.output),
        "rejected plan removed from Inbox",
    )
    quit_session(session)


def fixture_environment(data):
    home = data / "home"
    home.mkdir(mode=0o700)
    env = {
        "PATH": os.environ["PATH"],
        "HOME": str(home),
        "TMPDIR": str(data),
        "TERM": "xterm-256color",
        "LANG": "C",
        "VIMINIT": "set nocompatible",
        "WHIRLWIND_DATA_DIR": str(data),
    }
    for name in ("GOCACHE", "GOMODCACHE", "GOFLAGS"):
        if name in os.environ:
            env[name] = os.environ[name]
    if shutil.which("vim") is None:
        vi = shutil.which("vi")
        if vi is None or b"Vi IMproved" not in subprocess.check_output([vi, "--version"]):
            raise AssertionError("seeded terminal acceptance requires Vim")
        # Some Linux images expose Vim Tiny only as vi. Keep the real editor
        # and its PTY; skip only its unavailable syntax highlighting command.
        shim = data / "vim"
        shim.write_text(
            '#!/bin/sh\nexec "$WHIRLWIND_FIXTURE_VI" -n -c "setlocal filetype=markdown" -- "$7"\n'
        )
        shim.chmod(0o700)
        env["WHIRLWIND_FIXTURE_VI"] = vi
        env["PATH"] = f"{data}{os.pathsep}{env['PATH']}"
    return env


def marquee_session(session):
    see(session, b"Marquee fixture")
    if "MARQUEE-END" in terminal_text(session.output):
        raise AssertionError("fixture title fits before marquee scrolls")
    see(session, b"MARQUEE-END")
    quit_session(session)


def main():
    data = Path(sys.argv[1])
    env = fixture_environment(data)
    if sys.argv[2:] == ["marquee"]:
        session = PTYSession(env, columns=TERMINAL_COLUMNS)
        try:
            marquee_session(session)
        finally:
            session.close()
        return
    for drive in (initial_session, reopened_session):
        session = PTYSession(env, columns=TERMINAL_COLUMNS)
        try:
            drive(session, data)
        finally:
            session.close()
    print(
        "PASS: the shipped dashboard sent versioned mutations over the private Unix socket, "
        "archived a draft, rejected a stale decision and a separate plan, and approved the saved Vim edit."
    )


if __name__ == "__main__":
    main()
