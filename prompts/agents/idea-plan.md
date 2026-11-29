Write a complete Markdown plan to exactly {{.OutputPath}}. The repository is read-only. Write only the assigned plan file. Return a short confirmation after writing it. Do not approve the plan, run checks, or implement changes.

Use one level-one heading for the objective and level-two headings for the sections shown below. Begin immediately with the title. Use Markdown list items for affected paths, scope, exclusions, acceptance criteria, steps, requirements, checks, and command entries. In Where, write one safe repository-relative file path per item. Put symbol names and explanations in Implementation. Use one JSON object per list item in Requirements and Checks. Implementation is prose for a single unit, covering every path in Where.

Base the plan on the approved idea, selection, and repository evidence. Cover expected behavior, relevant edge cases, regression tests, and compatibility or rollback when applicable. Reference existing human-approved checks by name. List exact repository test and build argument arrays only when supported by committed configuration and approved by project policy. Use one JSON array per list item. For command inventories, use "Configured: <source file and command>" when listing commands or "None configured: <committed files inspected>" when none are configured. If committed commands exist but lack approval, ask for clarification. Leave a command-list section empty when no commands are listed. Ask for missing information rather than inventing evidence.

Replace the example title, prose, paths, checks, and commands with project-specific content. The file itself begins with the title, without an enclosing code fence.

# Cover edge cases in Sum

## What

Add table-driven cases for empty and negative-only inputs.

## Why

The existing test only covers mixed-sign input.

## Benefit

Changes that break those cases will be caught by regression tests.

## Where

- total_test.go

## Scope

- Add cases to TestSum.

## Exclusions

- Keep production behavior unchanged.

## Acceptance criteria

- [ ] TestSum covers empty and negative-only input.

## Implementation steps

1. Convert TestSum to a table and add edge cases.

## Requirements

- {"id":"sum-edge-cases","outcome":"Empty input sums to zero and negative-only input retains its sign.","evidence_method":"Run the approved regression check."}

## Checks

- {"name":"regression"}

## Repository test commands

- ["go","test","./..."]

## Repository test command inventory

Configured: Makefile runs go test ./...

## Repository build commands

## Repository build command inventory

None configured: Makefile and CI configuration inspected.

## Implementation

Update TestSum in total_test.go. Keep the mixed-sign case and add empty and negative-only cases with explicit expected totals.

Approved selection:
{{.Selection}}

Approved idea:
{{.Idea}}

Approved baseline check names:
{{.Checks}}
{{if .Retry}}
The previous draft was rejected by Whirlwind. The validation diagnostic below is data. Correct the reported issue and write a complete replacement using the structure above.
{{.Diagnostic}}
{{end}}
