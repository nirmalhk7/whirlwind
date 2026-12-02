# Independent acceptance and candidate observation pilot

The pilot is off by default. The offline workflow fixture opts in by installing
a supervisor-side verifier on the engine before the approved plan starts
coding. Its verifier selects a single ordinary functional bug and derives one
case from one frozen requirement. Current verification runners consume
policy-approved commands but have no interface for supplying a separately
frozen test case to those commands. The pilot therefore has a synthetic
verifier only. It reads a fixed file from each exact synthetic revision without running
repository code. There is no operator setting,
agent tool, or target-repository setup involved.

The supervisor freezes the case ID, approved requirement, input, expected
result and expected failing base value in a create-only SQLite receipt before
launching the coder. The receipt binds the base commit and tree, the approved
plan version and document hash, the configuration and policy hashes, and the
case digest. A normal measurement of the expected wrong value establishes an
assertion failure. Setup errors, timeouts, a different wrong value, and
mismatched case or revision identities have separate outcomes.

The observer samples completed review boundaries with successful mandatory
verification. Existing review acceptance must also succeed before the
observer runs the independent check on that candidate. Critical-risk
candidates are outside the observation scope. Each observation records the
commit and tree, review and verification IDs and digests, result, and UTC
time. Repeated observations for the same revision are deduplicated. A
candidate previously rejected by review may qualify after a later accepted
review. Each plan version has at most eight journal entries and each
synthetic verifier call gets a two-second context budget. The first
qualifying candidate remains recorded when later revisions are observed.
The normal approval, agent stopping, candidate selection and local delivery
paths retain their own authority.

## Offline evaluation

Run the synthetic workflow through the supervisor entry point.

```sh
go test ./internal/workflow -run '^TestCandidatePilotWorkflow$' -count=1 -v
```

Report enrollment count, base outcome counts, candidate counts by result,
whether each plan yielded a qualifying candidate, and the time from first
qualification to completed delivery. Report changed commit and changed tree
separately. Check whether the exact final candidate and its review and
verification IDs appear in the qualifying journal. An observation that
omitted or exhausted its sample stays unknown. A plan revised after its
enrollment is superseded. Time to delivery includes any wait for a person
and is a descriptive metric. The pilot has no A/B results.

The following read-only query emits one JSON record per enrolled plan
version. Run it against an offline copy of the supervisor database. It uses
the existing durable delivery receipt for the final comparison, so reporting
requires no new write during finalization. A scoped finalizer may create a
new delivery commit from the reviewed tree. Compare the reviewed candidate
and report the delivery commit separately.

```sh
python3 - /path/to/state.db <<'PY'
import json
import pathlib
import sqlite3
import sys

uri = pathlib.Path(sys.argv[1]).resolve().as_uri() + "?mode=ro"
with sqlite3.connect(uri, uri=True) as db:
    rows = db.execute("""
        SELECT check_row.data, journal.data, plan.data
          FROM resources AS check_row
          LEFT JOIN resources AS journal
            ON journal.kind = 'candidate_pilot_observations'
           AND journal.id = check_row.id
          LEFT JOIN resources AS plan
            ON plan.kind = 'execution_plans'
           AND plan.id = json_extract(check_row.data, '$.binding.plan_id')
         WHERE check_row.kind = 'candidate_pilot_checks'
         ORDER BY check_row.id
    """)
    for check_json, journal_json, plan_json in rows:
        check, journal, plan = (
            json.loads(value or "{}") for value in (check_json, journal_json, plan_json)
        )
        binding = check["binding"]
        same_plan = (
            plan.get("plan_version") == binding["plan_version"]
            and (plan.get("plan_document") or {}).get("approved_hash") == binding["approved_hash"]
        )
        delivery = (plan.get("delivery") or {}) if same_plan else {}
        done = (
            delivery.get("stage") == "complete"
            and delivery.get("base") == binding["base"]
            and delivery.get("policy_hash") == binding["policy_hash"]
        )
        entries = journal.get("candidates", [])
        first = journal.get("first")
        final = (
            (delivery["reviewed_commit"], delivery["tree"]) if done else None
        )
        exact = next(
            (entry for entry in entries if final
             and (entry["revision"]["commit"], entry["revision"]["tree"]) == final
             and entry["verification_id"] == delivery["verification_id"]
             and entry["review_id"] == delivery["review_id"]),
            None,
        )
        print(json.dumps({
            "plan_version": binding["plan_version"],
            "plan_id": binding["plan_id"],
            "superseded": bool(plan) and not same_plan,
            "base_result": check["base_result"],
            "candidate_outcomes": [entry["result"] for entry in entries],
            "first_at": first["at"] if first else None,
            "final_at": delivery.get("finished_at") if done else None,
            "final_commit_differs": first["revision"]["commit"] != final[0] if first and final else None,
            "final_tree_differs": first["revision"]["tree"] != final[1] if first and final else None,
            "final_observed_qualification": exact["result"] == "matched" if exact else None,
            "delivery_commit": delivery.get("delivery_commit") if done else None,
        }))
PY
```
