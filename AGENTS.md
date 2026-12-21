# Whirlwind

## Work from the checkout

- Start at the affected entry point. Follow existing package boundaries, callers, and nearby tests before adding a file or abstraction. Simplification must preserve shipped behavior.
- Use the shipped CLI and TUI to establish current behavior. Older plans and README links may describe the retired web UI, an earlier sandbox, or deleted docs. When asked to implement against the Whirlwind Plan, treat it as a specification and leave the source plan read-only unless explicitly asked to edit it.
- Keep plans, audits, and test findings in chat unless asked to save them. Don't create or restore `docs/` on your own. When asked to update `PLAN.md`, edit it in place and remove completed items only after verifying them.

## Protect operator state and enforcement

- Keep operator controls in the YAML selected by the launcher. A dashboard control must use the existing settings path. Permission to reset SQLite state does not extend to deleting or rewriting the operator's YAML. Use disposable settings, state, and checkouts for tests.
- In Go fixtures that share state with the launcher, open `store.StateDatabasePath(dataDir)` so the fixture and supervisor use the same database. Hard-code a legacy filename only when testing legacy state.
- Keep mandatory agent checks in the trusted runtime that owns the gate. Prove enforcement with an agent that omits the check entirely. A prompt instruction is insufficient evidence that completion is blocked on failure.

## Verify the operator's experience

- For end-to-end acceptance, drive the affected workflow through `./bin/whirlwind` as an operator. For dashboard changes, inspect what the terminal actually renders and exercise the relevant controls. Say which steps used fixtures and which ran live. Provider health, quota metadata, and ACP handshakes do not establish successful inference.
