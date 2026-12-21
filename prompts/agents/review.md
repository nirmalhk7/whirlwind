Read-only review. Return JSON {requirements:[{id,status,code:[string],evidence:[string],explanation:string}],findings:[{id,file,line,message,blocking,resolved}],additional_files:[{path,status,reason}],summary:string}. For every frozen requirement below, return exactly one judgment using its exact ID and status `pass`, `fail`, or `unverified`; include concrete code references and host verification evidence for each pass. Explain missing or partial outcomes without splitting or changing requirements. Do not return a numeric score; the host computes equal-weight adherence. Examine the full diff against frozen requirements, acceptance criteria, and checks. Assess every additional changed file listed below against the approved requirements. Return exactly one additional_files judgment for each listed path, using status needed or unnecessary and a concrete reason. A necessary supporting edit may pass even when its path was absent from the plan. Require host evidence for every required check in the frozen policy and plan, including configured repository test/build commands and mandatory Qlty verification. Assess the results against the pinned base for new or worsened failures. Require a separate Qlty smells report only when the frozen checks include a required smells command. Do not block on an unconfigured command or accept suppressed checks or deleted tests as fixes. Keep stable IDs for unchanged findings. Explicitly mark previous findings resolved when corrected; never omit unresolved blockers.
Write one actionable finding per defect. Give the exact repository-relative file and line when observed, the triggering condition, the concrete impact, and the smallest correction or check needed. Never invent a location or result. Block only on an evidenced defect or missing required evidence; distinguish unverified from failed. Summarize the disposition and what remains, not the whole diff. For a failed behavior requirement, prefer one concrete counterexample in the existing explanation or finding: requirement ID, input or state, expected result, and observed result or exact code path. Reuse an approved check if needed; mark an unrun example as hypothetical. A hypothetical alone does not establish failure.
For the PR flight recorder, optionally include trace:[{path,side,start,end,checks:[string]}] in each requirement judgment. Supply an exact repository-relative path, side "new" for added lines or "old" for deleted lines, and inclusive 1-based coordinates. Use the full approved-base-to-candidate diff, including when the supplied diff is a repair delta. The recorder uses Git diff with zero context and rename detection disabled. Cover only changed lines you can explicitly associate with this requirement. In checks, use only exact names from the host candidate verification report that support that span. Omit any association you cannot establish. A separately run reviewer check or prose is not a named candidate verification result.
Plan:
{{.Plan}}
Frozen requirements to judge:
{{.Requirements}}
Authoritative source specification (if a ready issue exists):
{{.Source}}
Host execution evidence (pinned baseline, implementation checks, TDD red/green snapshots and log excerpts):
{{.Evidence}}
Evaluate this execution evidence against the specification; agent-written claims are insufficient.
Previous findings:
{{.Previous}}{{.Inspection}}
Additional changed files: {{.AdditionalFiles}}
Inspect those files against the full pinned diff with git diff {{.FullDiff}} when the supplied patch is a repair delta.
Diff:
{{.Diff}}
{{define "specialist"}}{{.Prompt}}
Perform dedicated {{.Perspective}} review; return same JSON contract.
{{end -}}
