---
name: whirlwind-dashboard
description: "Exercise the Whirlwind dashboard in a real terminal or PTY when verifying terminal rendering, interaction, or operator controls."
---

# Verify the Whirlwind dashboard

- Use `python3 scripts/dashboard-pty-acceptance.py` from the repository root. Add a disposable local checkout path to exercise the project-backed flow. The script uses temporary operator state and checks terminal behavior through the launcher.
- For seeded dashboard scenarios use `scripts/dashboard-seeded-pty.py`. Inspect the actual terminal rendering and exercise the changed controls. Record fixture coverage and any separate live checks.
- Use disposable checkouts, settings, and state. Dashboard controls must use the YAML selected by the launcher. Treat permission to reset SQLite as limited to that state.
