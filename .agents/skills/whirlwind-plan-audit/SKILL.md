---
name: whirlwind-plan-audit
description: "Audit the current Whirlwind implementation against PLAN.md and identify test evidence and gaps."
---

# Audit the Whirlwind plan

- Read the requested `PLAN.md` items and trace each requirement into the shipped CLI or TUI, its implementation, and relevant tests.
- Report each item as verified, partial, missing, or blocked, with observed evidence and a runnable check for each gap. For enforcement, exercise an agent that omits the required check.
- Use `scripts/validate-plan-evidence.py` only when its archived and current evidence files exist. If unavailable, compare the live plan to observed evidence directly.
- Keep the audit in chat. Edit `PLAN.md` only when explicitly asked, removing completed items only after verifying them.
