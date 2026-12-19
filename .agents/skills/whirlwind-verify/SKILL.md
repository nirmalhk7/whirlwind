---
name: whirlwind-verify
description: "Verify Whirlwind changes with the Go, Node, and build checks. Use for repo checks and implementation verification."
---

# Verify Whirlwind

- Use the Makefile as the source of truth. Run scoped checks first, then `make check` for full code verification. It runs formatting checks, architecture tests, the Go race suite, Node tests, vet and build.
- Verify the affected operator workflow through `./bin/whirlwind`. For terminal interaction use the [dashboard workflow](../whirlwind-dashboard/SKILL.md).
- Record commands and results. Say which steps ran with fixtures and which ran live. Provider health, quota metadata, and handshakes cannot establish successful inference.
