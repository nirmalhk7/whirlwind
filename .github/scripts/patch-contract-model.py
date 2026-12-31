"""Finite model of scoped local delivery.

Bounds: one plan, two versions, two ordered units, two checks, two candidate
commits, one ownership loss. A published ref is durable and fixed. Git contents,
process scheduling, other plans and human rejection are abstracted away.
Progress assumes approval, successful checks and review, and a suffix without
further failures or revocation in which enabled progress steps run.
"""

from collections import deque
from dataclasses import dataclass, replace
from typing import Callable


@dataclass(frozen=True)
class State:
    version: int = 0
    approved: bool = False
    units: int = 0
    attributed: int = 0
    head: int = 0
    checks: int = 0
    scope: bool = False
    review: bool = False
    generation: int = 0
    owner: bool = True
    intent: tuple = ()
    ref: tuple = ()
    ref_generation: int | None = None
    receipt: tuple = ()

    @property
    def key(self):
        return self.version, self.head

    @property
    def editing(self):
        return all((self.approved, self.owner, not self.intent, not self.ref))

    @property
    def candidate(self):
        return self.editing and self.units == 2

    @property
    def pending_publication(self):
        return self.review and bool(self.intent) and not self.ref


@dataclass(frozen=True)
class Rule:
    name: str
    enabled: Callable
    apply: Callable


PROGRESS = (
    Rule("approve", lambda s: not s.approved, lambda s: replace(s, approved=True)),
    Rule("claim replacement", lambda s: not s.owner, lambda s: replace(s, owner=True)),
    Rule(
        "integrate unit",
        lambda s: s.editing and s.units < 2,
        lambda s: replace(s, units=s.units + 1, attributed=s.attributed + 1),
    ),
    Rule("check scope", lambda s: s.candidate and not s.scope, lambda s: replace(s, scope=True)),
    Rule(
        "check 1",
        lambda s: s.candidate and not s.checks & 1,
        lambda s: replace(s, checks=s.checks | 1),
    ),
    Rule(
        "check 2",
        lambda s: s.candidate and not s.checks & 2,
        lambda s: replace(s, checks=s.checks | 2),
    ),
    Rule(
        "accept review",
        lambda s: all((s.candidate, s.scope, s.checks == 3, not s.review)),
        lambda s: replace(s, review=True),
    ),
    Rule("save intent", lambda s: s.candidate and s.review, lambda s: replace(s, intent=s.key)),
    Rule(
        "create ref",
        lambda s: s.owner and s.pending_publication,
        lambda s: replace(s, ref=s.intent, ref_generation=s.generation),
    ),
    Rule(
        "save receipt",
        lambda s: all((s.owner, s.ref, s.ref == s.intent)),
        lambda s: replace(s, receipt=s.ref),
    ),
)

INTERFERENCE = (
    Rule(
        "revise",
        lambda s: all((s.approved, s.version == 0, not s.ref)),
        lambda s: State(version=1, owner=s.owner, generation=s.generation),
    ),
    Rule(
        "lose owner",
        lambda s: s.owner and s.generation == 0,
        lambda s: replace(s, owner=False, generation=1),
    ),
    Rule(
        "repair",
        lambda s: s.candidate and s.head == 0,
        lambda s: replace(s, head=1, checks=0, scope=False, review=False),
    ),
)

BROKEN = (
    Rule(
        "complete unit with sibling path",
        lambda s: s.editing and s.units == 0,
        lambda s: replace(s, units=1),
    ),
    Rule(
        "repair retains evidence",
        lambda s: s.candidate and s.checks != 0,
        lambda s: replace(s, head=1),
    ),
    Rule(
        "create substituted ref",
        lambda s: s.owner and s.pending_publication,
        lambda s: replace(s, ref=(s.version, 1 - s.head), ref_generation=s.generation),
    ),
    Rule(
        "publish after ownership loss",
        lambda s: not s.owner and s.pending_publication,
        lambda s: replace(s, ref=s.intent, ref_generation=0),
    ),
    Rule(
        "publish from stale generation after replacement",
        lambda s: s.owner and s.generation == 1 and s.pending_publication,
        lambda s: replace(s, ref=s.intent, ref_generation=0),
    ),
    Rule(
        "record receipt before publication",
        lambda s: s.owner and bool(s.intent) and not s.ref,
        lambda s: replace(s, receipt=s.intent),
    ),
    Rule(
        "record receipt for another candidate",
        lambda s: s.owner and bool(s.ref),
        lambda s: replace(s, receipt=(s.version, 1 - s.head)),
    ),
    Rule(
        "record receipt after ownership loss",
        lambda s: not s.owner and bool(s.ref),
        lambda s: replace(s, receipt=s.ref),
    ),
    Rule(
        "accept missing check",
        lambda s: all((s.candidate, s.scope, s.checks != 3, not s.review)),
        lambda s: replace(s, review=True),
    ),
)


def successors(state, rules):
    if not state.receipt:
        for rule in rules:
            if rule.enabled(state):
                yield rule.name, rule.apply(state)


def safe(before, after):
    publication = not after.ref or all(
        (
            after.approved,
            after.ref == after.key,
            after.ref == after.intent,
            after.units == 2,
            after.scope,
            after.review,
            after.checks == 3,
        )
    )
    if not delivery_transition_safe(before, after):
        return False
    changed = before.version == after.version and before.head != after.head
    retained_evidence = any((after.checks, after.scope, after.review))
    return all((after.units == after.attributed, publication, not (changed and retained_evidence)))


def delivery_transition_safe(before, after):
    if not publication_owner_matches(before, after):
        return False
    if not after.receipt:
        return True
    return before.owner and after.receipt == before.ref == after.ref == after.intent


def publication_owner_matches(before, after):
    if before.ref:
        return before.ref == after.ref and before.ref_generation == after.ref_generation
    if not after.ref:
        return after.ref_generation is None
    return before.owner and after.ref_generation == before.generation


def explore(rules):
    start = State()
    visited = {start: ()}
    frontier = deque([start])
    edges = 0
    while frontier:
        before = frontier.popleft()
        for name, after in successors(before, rules):
            edges += 1
            trace = visited[before] + (name,)
            if not safe(before, after):
                return visited, edges, trace
            if after not in visited:
                visited[after] = trace
                frontier.append(after)
    return visited, edges, ()


def always_completes(states):
    # Least fixed point of states whose every enabled progress successor
    # completes. A stuck state or a progress cycle remains outside the set.
    good = {s for s in states if s.receipt}
    while True:
        previous = len(good)
        for state in states:
            following = [s for _, s in successors(state, PROGRESS)]
            if following and all(s in good for s in following):
                good.add(state)
        if len(good) == previous:
            return len(good) == len(states)


if __name__ == "__main__":
    rules = PROGRESS + INTERFERENCE
    states, edges, counterexample = explore(rules)
    assert not counterexample, counterexample
    assert always_completes(states)
    print(f"safe on {len(states)} states and {edges} transitions; all quiescent suffixes finish")
    for broken in BROKEN:
        _, _, counterexample = explore(rules + (broken,))
        assert broken.name in counterexample
        print(broken.name + ": " + " -> ".join(counterexample))
