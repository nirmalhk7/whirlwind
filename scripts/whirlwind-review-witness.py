#!/usr/bin/env python3
"""Offline differential witness spike. Read source files, not Whirlwind state."""

import argparse
import json
from pathlib import Path
import sqlite3

REQ = "Return the newest review for this exact, case-sensitive plan version."
PLAN = "plan_%:2"

WITNESSES = {
    "happy path": [("plan_%:2:a", "right", "1")],
    "neighboring version": [
        ("plan_%:2:a", "right", "1"),
        ("plan_%:20:x", "wrong", "9"),
    ],
    "timestamp priority": [("plan_%:2:z", "older", "1"), ("plan_%:2:a", "newer", "2")],
    "stable tie": [("plan_%:2:a", "first", "2"), ("plan_%:2:z", "last", "2")],
    "case-sensitive identity": [
        ("plan_%:2:a", "right", "1"),
        ("PLAN_%:2:z", "wrong", "9"),
    ],
    "legacy byte-backed ID": [
        ("plan_%:2:z", "text", "2"),
        (b"plan_%:2:a", "blob", "2"),
    ],
    "empty exact slice": [("plan_%:20:x", "wrong", "9")],
}


def old_selection(db, plan):
    prefix = (plan + ":").encode()
    last = None
    for identity, payload in db.execute(
        "SELECT id,data FROM resources WHERE kind='reviews' ORDER BY updated_at,id"
    ):
        raw = identity.encode() if isinstance(identity, str) else identity
        if raw.startswith(prefix):
            last = payload
    return last


def observed(db, query, lo, hi):
    result = db.execute(query, (lo, hi, lo, hi)).fetchone()
    return result[0] if result else None


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "checkout", type=Path, help="Whirlwind checkout at PR #146 or later"
    )
    args = parser.parse_args()
    store = args.checkout / "internal" / "store"
    schema = (store / "schema.sql").read_text(encoding="utf-8")
    source = (store / "review_lookup.go").read_text(encoding="utf-8")
    query = source.split("const latestPlanReviewSQL = `", 1)[1].split("`", 1)[0]
    lo, hi = PLAN + ":", PLAN + ";"
    trials = {
        "accept neighboring version": (query, PLAN, "plan_%:3"),
        "prefer ID over last update": (
            query.replace(
                "ORDER BY updated_at DESC,id DESC", "ORDER BY id DESC,updated_at DESC"
            ),
            lo,
            hi,
        ),
        "prefer first ID on ties": (
            query.replace("id DESC LIMIT", "id ASC LIMIT"),
            lo,
            hi,
        ),
        "case-insensitive lookup": (
            query.replace("COLLATE BINARY", "COLLATE NOCASE"),
            lo,
            hi,
        ),
        "ignore legacy byte-backed IDs": (
            query.replace("CAST(? AS BLOB)", "?"),
            lo,
            hi,
        ),
        "prefer earliest update": (
            query.replace("updated_at DESC", "updated_at ASC"),
            lo,
            hi,
        ),
    }
    results = {
        name: {"happy_path_passed": None, "counterexamples": []} for name in trials
    }
    proof = []
    for name, fixture in WITNESSES.items():
        with sqlite3.connect(":memory:") as db:
            db.executescript(schema)
            db.executemany(
                "INSERT INTO resources VALUES ('reviews',?,1,?,?)",
                [(ident, json.dumps(payload), at) for ident, payload, at in fixture],
            )
            expected = old_selection(db, PLAN)
            actual = observed(db, query, lo, hi)
            if expected != actual:
                raise SystemExit(
                    f"Current query differs from trusted reference: {name}"
                )
            proof.append(name)
            for label, (candidate, left, right) in trials.items():
                value = observed(db, candidate, left, right)
                if name == "happy path":
                    results[label]["happy_path_passed"] = expected == value
                elif expected != value:
                    results[label]["counterexamples"].append(name)
    if any(
        not trial["happy_path_passed"] or not trial["counterexamples"]
        for trial in results.values()
    ):
        raise SystemExit(
            "A mutation did not exhibit the expected smoke/witness contrast"
        )
    print(
        json.dumps(
            {"requirement": REQ, "reference_parity": proof, "trials": results}, indent=2
        )
    )


if __name__ == "__main__":
    main()
