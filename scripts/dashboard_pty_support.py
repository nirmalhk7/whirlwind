"""PTY lifecycle helpers for the dashboard acceptance script."""

import fcntl
import os
import pty
import re
import select
import signal
import struct
import termios
import time


REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
ENTRY = os.path.join(REPO, "bin", "whirlwind")
TERMINAL_TOKEN = re.compile(
    r"\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b\[[0-?]*[ -/]*[@-~]|"
    r"\x1b[()][A-Za-z0-9]|\x1b[@-_]|[\r\n\b]|[^\x00-\x1f\x7f]+"
)


def terminal_text(output, rows, columns):
    """Reconstruct visible text from tcell's positioned redraws."""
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


class PTYSession:
    def __init__(self, env, *, rows=32, columns=112, entry=ENTRY, cwd=REPO):
        self.pid, self.master = pty.fork()
        if self.pid == 0:
            fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack("HHHH", rows, columns, 0, 0))
            os.chdir(cwd)
            os.execve(entry, [entry, "dashboard"], env)
        self.rows, self.columns = rows, columns
        self.output = bytearray()
        self.reaped = False

    def screen_text(self):
        return terminal_text(self.output, self.rows, self.columns)

    def child_status(self, options):
        try:
            waited, status = os.waitpid(self.pid, options)
        except ChildProcessError:
            return 0
        if waited:
            self.reaped = True
            return status
        return None

    def read_available(self, timeout):
        ready, _, _ = select.select([self.master], [], [], timeout)
        if not ready:
            return True
        try:
            chunk = os.read(self.master, 65536)
        except OSError:
            return False
        if not chunk:
            return False
        self.output.extend(chunk)
        return True

    def terminate(self):
        # pty.fork gives this test its own session/process group. Terminate the
        # whole owned launcher group, drain output and never wait indefinitely.
        for requested_signal in (signal.SIGTERM, signal.SIGKILL):
            try:
                os.killpg(self.pid, requested_signal)
            except ProcessLookupError:
                pass
            deadline = time.monotonic() + 2
            while time.monotonic() < deadline:
                status = self.child_status(os.WNOHANG)
                if status is not None:
                    return status
                self.read_available(0.05)
                time.sleep(0.01)
        raise RuntimeError(
            f"owned PTY process group {self.pid} did not reap; output={bytes(self.output)[-4000:]!r}"
        )

    def wait_for_render(self, *required_markers):
        deadline = time.monotonic() + 60
        while True:
            screen = self.screen_text()
            absent = [marker for marker in required_markers if marker not in screen]
            if not absent:
                return
            if time.monotonic() >= deadline or not self.read_available(0.2):
                break
            result = self.child_status(os.WNOHANG)
            if result is not None:
                raise AssertionError(
                    f"dashboard exited before rendering {absent!r}, exit={exit_code(result)}:\n"
                    f"{self.screen_text()}"
                )
        raise AssertionError(f"dashboard screen missed {absent!r}:\n{self.screen_text()}")

    def quit_and_wait(self):
        os.write(self.master, b"q")
        deadline = time.monotonic() + 20
        while time.monotonic() < deadline:
            result = self.child_status(os.WNOHANG)
            if result is not None:
                return exit_code(result)
            self.read_available(0.1)
            time.sleep(0.01)
        status = self.terminate()
        raise AssertionError(f"dashboard remained open after q, exit={exit_code(status)}")

    def close(self):
        try:
            if not self.reaped:
                self.terminate()
        finally:
            os.close(self.master)


def dashboard_pty(
    env,
    *,
    rows=32,
    columns=112,
    check_help=False,
    project_marker="No projects",
    entry=ENTRY,
    cwd=REPO,
):
    session = PTYSession(env, rows=rows, columns=columns, entry=entry, cwd=cwd)
    try:
        main_view = ("Projects", "Agents", "Runs", "Inbox", project_marker, "Whirlwind |")
        session.wait_for_render(*main_view)
        if check_help:
            os.write(session.master, b"?")
            session.wait_for_render("Keyboard instructions", "Tab/Shift-Tab panels")
            os.write(session.master, b"\x1b")
            session.wait_for_render(*main_view)
        code = session.quit_and_wait()
        if code != 0:
            raise AssertionError(
                f"dashboard did not exit cleanly after q (exit={code}): {bytes(session.output)[-4000:]!r}"
            )
    finally:
        session.close()


def exit_code(status):
    if os.WIFEXITED(status):
        return os.WEXITSTATUS(status)
    if os.WIFSIGNALED(status):
        return 128 + os.WTERMSIG(status)
    return status
