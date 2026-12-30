"""Drive the shipped dashboard through two PTYs with seeded supervisor state."""

import json
import os
import re
from pathlib import Path
import shutil
import sqlite3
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
            raise AssertionError(f"waiting for {description}:\n{session.screen_text()}")


def see(session, marker, start=0, *, raw=False):
    def rendered():
        if len(session.output) <= start:
            return False
        if raw:
            return marker in session.output[start:]
        return marker.decode("ascii") in session.screen_text()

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
        header = session.screen_text().splitlines()[0]
        return "Projects" in header[:26] and "Inbox" in header[26:]

    checked_wait(session, restored_main, "restored dashboard panel headers")


def quit_session(session):
    if code := session.quit_and_wait():
        raise AssertionError(f"dashboard exited {code}: {bytes(session.output)[-7000:]!r}")


def idea(session):
    step(session, b"v", b"Saved idea and provenance")


def find_inbox_row(session, title, status=None):
    lines = session.screen_text().splitlines()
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
    see(session, b"Decline fixture proposal")
    column, row = find_inbox_row(session, "Decline fixture proposal", "draft")
    send(session, f"\x1b[<35;{column};{row}M".encode("ascii"))
    click_text(session, "[Menu]")
    see(session, b"Projects actions")
    click_text(session, "[Close]")
    see(session, b"Draft export idea")
    if "Changes requested" in session.screen_text():
        raise AssertionError("automatic reviewer handoff appeared in Inbox")
    send(session, b"\t\t\t")
    select_plan(session, 2, b"Which fixture encoding?")
    (data / "block-snapshot").touch()
    try:
        checked_wait(
            session,
            lambda: (data / "block-snapshot-entered").exists(),
            "blocked background snapshot",
        )
        step(session, b"?", b"Keyboard instructions")
        if "Run ID (Projects)" in session.screen_text():
            raise AssertionError("keyboard help offers manual ideation")
        close_modal(session)
        click_text(session, "Decline fixture proposal", button=2)
        see(session, b"Inbox actions")
        close_modal(session)
        start = send(session, b"c")
        checked_wait(
            session,
            lambda: len(session.output) > start
            and any(
                text in session.screen_text()
                for text in ("highlight a plan in Inbox", "Save answers")
            ),
            "guidance for a plan shortcut on an unrelated Inbox proposal",
        )
        if "Save answers" in session.screen_text():
            raise AssertionError("Inbox proposal opened a different plan's questions")
        send(session, b"\t")
    finally:
        (data / "block-snapshot-release").touch()
    send(session, b"i")
    see(session, b"fixture-fail")
    runs = session.screen_text()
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
    close_modal(session)
    send(session, b"\t")
    checked_wait(
        session,
        lambda: any(
            re.search(r"\b\d{2}/\d{2} \d{2}:\d{2} [o·] draft\b", line)
            and "4324a08f" in line
            and "Draft export idea" in line
            for line in session.screen_text().splitlines()
        ),
        "short date, time, and idea ID displayed on its Inbox row",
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
    see(session, b"sandbox recovery status unverified")
    idea(session)
    see(session, b"Export resultsAPPROVED")
    decision(session, data, "idea.approve", 1, b"\t" * 5 + ENTER)
    checked_wait(
        session,
        lambda: find_inbox_row(session, "Draft advanced elsewhere", "preapproved") is not None,
        "draft approval reflected in Inbox",
    )
    step(
        session, inbox_row_click(session, "Active planning idea", "preapproved"), b"Cancel planning"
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
    checked_wait(
        session,
        lambda: "Decline fixture proposal" not in session.screen_text(),
        "archived idea removed from Inbox",
    )

    see(session, b"awaiting_approval")
    step(
        session,
        inbox_row_click(session, "Verify fixture output", "awaiting_approval"),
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
    see(session, b"sandbox recovery status unverified")
    select_plan(
        session, 1, b"State: plan_approval", expected_title=b"Verify revised fixture output"
    )
    open_plan_review(session, b"Verify revised fixture output")
    decision(session, data, "plan.review", 1, approve_button_click(session))
    checked_wait(
        session,
        lambda: find_inbox_row(session, "Verify revised fixture output", "approved") is not None,
        "approved plan still in Inbox with approved status",
    )
    checked_wait(
        session,
        lambda: find_inbox_row(session, "Inspect plan in review", "reviewing") is not None,
        "reviewing plan in Inbox with reviewing status",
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
    select_plan(session, 2, b"Failing test: FAIL src/__tests__/seoPages.test.ts", keep_open=True)
    see(session, b"TypeError: Cannot read properties of undefined")
    close_modal(session)
    answer_fixture_question(session, data)
    step(
        session,
        inbox_row_click(session, "Inspect completed fixture", "delivered"),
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
        lambda: "Inbox" in session.screen_text().splitlines()[0]
        and "Reject fixture plan" not in session.screen_text(),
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
    for name in ("GOCACHE", "GOMODCACHE", "GOPATH", "GOFLAGS"):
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
            "#!/bin/sh\n"
            "for arg do\n"
            "    shift\n"
            '    if [ "$arg" = "syntax enable" ]; then arg=; fi\n'
            '    set -- "$@" "$arg"\n'
            "done\n"
            'exec "$WHIRLWIND_FIXTURE_VI" "$@"\n'
        )
        shim.chmod(0o700)
        env["WHIRLWIND_FIXTURE_VI"] = vi
        env["PATH"] = f"{data}{os.pathsep}{env['PATH']}"
    return env


def marquee_session(session):
    see(session, b"Marquee fixture")
    if "MARQUEE-END" in session.screen_text():
        raise AssertionError("fixture title fits before marquee scrolls")
    see(session, b"MARQUEE-END")
    quit_session(session)


def checkout_session(session):
    see(session, b"Terminal Fixture")
    click = inbox_row_click(session, "Completed checkout fixture", "delivered")
    step(session, click + ENTER, b"Approved document hash: approved-fixture-hash")
    step(session, b"G", b"git -C '/tmp/delivered-fixture' switch --detach 'delivered-fixture'")
    see(session, b"branch: delivery/fixture | commit: delivered-fixture")
    close_modal(session)
    quit_session(session)
    print("PASS: completed Inbox row opened the approved plan and its exact checkout command")


def mouse_button(column, row, button=0):
    return f"\x1b[<{button};{column};{row}M\x1b[<{button};{column};{row}m".encode("ascii")


def approve_button_click(session):
    def button():
        for row, line in enumerate(session.screen_text().splitlines(), 1):
            if "Request changes" in line and (match := re.search(r"\bApprove\b", line)):
                return match.start() + 1, row
        return None

    checked_wait(session, button, "Approve and Request changes buttons on the same row")
    return mouse_button(*button())


def click_text(session, marker, button=0):
    see(session, marker.encode("ascii"))
    for row, line in enumerate(session.screen_text().splitlines(), 1):
        if marker in line:
            send(session, mouse_button(line.index(marker) + 1, row, button))
            return


def hover_text(session, marker):
    see(session, marker.encode("ascii"))
    for row, line in enumerate(session.screen_text().splitlines(), 1):
        if marker in line:
            column = line.index(marker) + 1
            send(session, f"\x1b[<35;{column};{row}M".encode("ascii"))
            return


def mouse_inspection_session(session):
    see(session, b"Projects")
    click_text(session, "[Menu]")
    see(session, b"Projects actions")
    hover_text(session, "Keyboard and mouse help")
    step(session, ENTER, b"Keyboard instructions")
    click_text(session, "[Close]")
    see(session, b"Projects")
    hover_text(session, "Agents")
    click_text(session, "[Menu]")
    see(session, b"Agents actions")
    click_text(session, "Open agent queues")
    see(session, b"Agent queues and connections")
    click_text(session, "[Close]")
    see(session, b"Projects")
    quit_session(session)
    print(
        "PASS: SGR pointer hover selected a dormant action without clicking it, "
        "and mouse navigation closed both dialogs."
    )


def hover_settings(enabled=None):
    document = {"version": 1, "workers": {}, "providers": [], "agents": {}}
    if enabled is not None:
        document["dashboard"] = {"hover_select": enabled}
    return json.dumps(document)


def wait_for_preference_poll(session):
    deadline = time.monotonic() + 2.1
    while time.monotonic() < deadline:
        if not session.read_available(0.1):
            raise AssertionError("dashboard exited while reloading preferences")


def assert_hover_focus(session, expected_menu):
    for row, line in enumerate(session.screen_text().splitlines(), 1):
        if "Terminal Fixture" in line[:26]:
            send(session, mouse_button(line.index("Terminal Fixture") + 1, row, button=2))
            break
    see(session, b"Projects actions")
    close_modal(session)
    checked_wait(
        session, lambda: find_inbox_row(session, "Decline fixture proposal"), "decline fixture row"
    )
    column, row = find_inbox_row(session, "Decline fixture proposal")
    send(session, f"\x1b[<35;{column};{row}M".encode("ascii"))
    click_text(session, "[Menu]")
    see(session, expected_menu)
    close_modal(session)


def check_hover_reload(session, settings):
    assert_hover_focus(session, b"Projects actions")
    click_text(session, "[Menu]")
    see(session, b"Projects actions")
    replacement = settings.with_suffix(".tmp")
    replacement.write_text(hover_settings(True), encoding="utf-8")
    replacement.replace(settings)
    wait_for_preference_poll(session)
    see(session, b"Projects actions")
    close_modal(session)
    assert_hover_focus(session, b"Inbox actions")

    settings.write_text("dashboard: [", encoding="utf-8")
    wait_for_preference_poll(session)
    assert_hover_focus(session, b"Inbox actions")
    settings.unlink()
    wait_for_preference_poll(session)
    assert_hover_focus(session, b"Projects actions")
    settings.write_text(hover_settings(), encoding="utf-8")
    wait_for_preference_poll(session)
    assert_hover_focus(session, b"Projects actions")
    settings.write_text(hover_settings(True), encoding="utf-8")
    wait_for_preference_poll(session)
    print("PASS: one open dashboard reloaded hover settings from its custom YAML.")


def mouse_session(session, settings):
    see(session, b"Draft export idea")
    check_hover_reload(session, settings)
    click_text(session, "[Menu]")
    see(session, b"Projects actions")
    click_text(session, "Keyboard and mouse help")
    see(session, b"Keyboard instructions")
    click_text(session, "[Close]")
    see(session, b"Draft export idea")

    click_text(session, "Terminal Fixture")
    see(session, b"Project setup: fixture-project-setup")
    click_text(session, "[Close]")
    see(session, b"Draft export idea")

    click_text(session, "fixture-fail")
    see(session, b"Run error: fixture ideation failed")
    click_text(session, "[Close]")
    see(session, b"Draft export idea")

    click_text(session, "Agents")
    see(session, b"Agent queues and connections")
    click_text(session, "[Close]")
    checked_wait(
        session,
        lambda: find_inbox_row(session, "Decline fixture proposal", "draft"),
        "draft row after closing agent inspection",
    )
    column, row = find_inbox_row(session, "Decline fixture proposal", "draft")
    send(session, f"\x1b[<35;{column};{row}M".encode("ascii"))
    # The next click opens the menu for the panel selected by pointer motion.
    click_text(session, "[Menu]")
    see(session, b"Inbox actions")
    click_text(session, "Open selected Inbox item")
    see(session, b"Saved idea and provenance")
    see(session, b"Idea: rejected-idea")
    click_text(session, "[Close]")
    see(session, b"Draft export idea")

    # The final Inbox row is the plan in review. One wheel step from the
    # preceding row should select it without opening it.
    checked_wait(
        session, lambda: find_inbox_row(session, "Inspect plan in review"), "reviewing Inbox row"
    )
    column, row = find_inbox_row(session, "Inspect plan in review")
    send(session, f"\x1b[<35;{column};{row - 1}M\x1b[<65;{column};{row - 1}M".encode("ascii"))
    click_text(session, "[Menu]")
    click_text(session, "Open selected Inbox item")
    see(session, b"State: review")
    click_text(session, "[Close]")
    see(session, b"Draft export idea")

    click_text(session, "Inspect plan in review", button=2)
    see(session, b"Inbox actions")
    click_text(session, "Open selected Inbox item")
    see(session, b"State: review")
    click_text(session, "[Close]")
    see(session, b"Draft export idea")
    click_text(session, "[Menu]")
    click_text(session, "Quit dashboard")
    deadline = time.monotonic() + TIMEOUT
    while time.monotonic() < deadline:
        status = session.child_status(os.WNOHANG)
        if status is not None:
            if status != 0:
                raise AssertionError(f"mouse quit exited with wait status {status}")
            return
        if not session.read_available(0.05):
            time.sleep(0.05)  # The PTY can close before the launcher is reaped.
    raise AssertionError("mouse quit left the dashboard running")


def live_database_session(session, data):
    see(session, b"read-only database inspection")
    click_text(session, "Inspect plan in review")
    see(session, b"State: review")
    with sqlite3.connect(data / "index.db") as db:
        updated = db.execute(
            "UPDATE resources SET data=json_set(data,'$.stage','repair',"
            "'$.error','Saved repair blocker'), version=version+1 "
            "WHERE kind='execution_plans' AND id='reviewing-plan' AND version=1"
        )
        if updated.rowcount != 1:
            raise AssertionError("SQLite did not commit exactly one expected fixture row")
    see(session, b"State: repair")
    see(session, b"Saved repair blocker")
    close_modal(session)
    see(session, b"read-only database inspection")
    quit_session(session)
    print("PASS: an open read-only dashboard rendered the next committed plan revision")


def runs_session(session):
    see(session, b"RunFixtureReview")
    if "fixture-complete-run" in session.screen_text():
        raise AssertionError("compact Runs displayed completed history")
    before_click = len(session.output)
    click_text(session, "RunFixtureReview")
    seen = see(session, b"FAILED-RUN-LOG-MARKER", before_click, raw=True)
    if b"COMPLETED-RUN-LOG-MARKER" in session.output[before_click:seen]:
        raise AssertionError("clicked failed run showed another run's log")
    close_modal(session)

    step(session, b"R", b"All runs (2)")
    see(session, b"RunFixtureFinalizer")
    before_click = len(session.output)
    click_text(session, "fixture-complete-run")
    seen = see(session, b"COMPLETED-RUN-LOG-MARKER", before_click, raw=True)
    if b"FAILED-RUN-LOG-MARKER" in session.output[before_click:seen]:
        raise AssertionError("clicked completed run showed another run's log")
    step(session, ESCAPE, b"All runs (2)")
    close_modal(session)
    quit_session(session)
    print(
        "PASS: shipped dashboard mouse clicks opened the matching saved logs; "
        "Shift+R and Esc navigated the full history."
    )


def main():
    data = Path(sys.argv[1])
    env = fixture_environment(data)
    modes = {
        "runs": runs_session,
        "marquee": marquee_session,
        "checkout": checkout_session,
        "live-database": lambda session: live_database_session(session, data),
        "mouse-inspection": mouse_inspection_session,
    }
    if len(sys.argv) == 3 and sys.argv[2] in modes:
        if sys.argv[2] == "mouse-inspection":
            settings = data / "mouse-settings.yaml"
            settings.write_text(hover_settings(True), encoding="utf-8")
            env["WHIRLWIND_SETTINGS_FILE"] = str(settings)
        rows, columns = (24, 80) if sys.argv[2] == "mouse-inspection" else (32, TERMINAL_COLUMNS)
        session = PTYSession(env, rows=rows, columns=columns)
        try:
            modes[sys.argv[2]](session)
        finally:
            session.close()
        return
    settings = data / "custom-dashboard.yaml"
    settings.write_text(hover_settings(False), encoding="utf-8")
    mouse = PTYSession({**env, "WHIRLWIND_SETTINGS_FILE": str(settings)}, columns=TERMINAL_COLUMNS)
    try:
        mouse_session(mouse, settings)
    finally:
        mouse.close()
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
