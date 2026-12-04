-- Tables used by this fixture, frozen from main at 6440148856d8490ffeef0e826e6f181f4f531ce6.
CREATE TABLE resources (
    kind TEXT NOT NULL,
    id TEXT NOT NULL,
    version INTEGER NOT NULL CHECK(version > 0),
    data TEXT NOT NULL CHECK(json_valid(data)),
    updated_at TEXT NOT NULL,
    PRIMARY KEY(kind, id)
);

CREATE TABLE projects (
    project_id TEXT PRIMARY KEY NOT NULL,
    project_name TEXT NOT NULL,
    project_path TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'draft' CHECK(status IN ('draft','approved','error','complete')),
    timestamp TEXT NOT NULL
);

CREATE TABLE events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    kind TEXT NOT NULL,
    resource_id TEXT NOT NULL,
    data TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE TABLE idempotency (
    key TEXT PRIMARY KEY,
    fingerprint TEXT NOT NULL,
    status INTEGER NOT NULL,
    body BLOB NOT NULL
);

CREATE TABLE artifacts (
    id TEXT PRIMARY KEY,
    attempt_id TEXT NOT NULL,
    attempt_kind TEXT NOT NULL DEFAULT 'sessions' CHECK(attempt_kind IN ('sessions', 'verification')),
    kind TEXT NOT NULL,
    content_type TEXT NOT NULL,
    bytes INTEGER NOT NULL,
    stored_bytes INTEGER NOT NULL,
    sha256 TEXT NOT NULL,
    truncated INTEGER NOT NULL,
    created_at TEXT NOT NULL,
    content BLOB NOT NULL,
    stream_key TEXT NOT NULL DEFAULT '',
    FOREIGN KEY(attempt_kind, attempt_id) REFERENCES resources(kind, id)
);

CREATE TABLE attempt_events (
    sequence INTEGER PRIMARY KEY AUTOINCREMENT,
    attempt_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    artifact_id TEXT NOT NULL REFERENCES artifacts(id),
    replay INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    metadata TEXT NOT NULL DEFAULT '{}' CHECK(json_valid(metadata))
);

CREATE TABLE ideation_runs (
    run_id TEXT PRIMARY KEY,
    project_id TEXT NOT NULL,
    repository_revision TEXT NOT NULL DEFAULT '',
    configuration_hash TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK(status IN ('queued','running','completed','partial','error','paused')),
    created_at TEXT NOT NULL,
    finished_at TEXT NOT NULL DEFAULT '',
    error_reason TEXT NOT NULL DEFAULT '',
    history_token_limit INTEGER NOT NULL DEFAULT 0 CHECK(history_token_limit>=0),
    history_tokens_used INTEGER NOT NULL DEFAULT 0 CHECK(history_tokens_used>=0 AND history_tokens_used<=history_token_limit),
    UNIQUE(run_id, project_id)
);

CREATE TABLE ideas (
    idea_id TEXT PRIMARY KEY NOT NULL,
    project_id TEXT NOT NULL REFERENCES projects(project_id),
    run_id TEXT NOT NULL,
    idea_title TEXT NOT NULL,
    idea_type TEXT NOT NULL CHECK(idea_type IN ('expand','optimize','harden','simplify')),
    what TEXT NOT NULL,
    why TEXT NOT NULL,
    "where" TEXT NOT NULL,
    how TEXT NOT NULL,
    status TEXT NOT NULL CHECK(status IN ('draft','approved','in_process','error','complete')),
    timestamp TEXT NOT NULL,
    FOREIGN KEY(run_id,project_id) REFERENCES ideation_runs(run_id,project_id),
    UNIQUE(idea_id,run_id)
);

CREATE TABLE plans (
    plan_id TEXT PRIMARY KEY NOT NULL,
    idea_id TEXT NOT NULL UNIQUE REFERENCES ideas(idea_id),
    plan_path TEXT NOT NULL CHECK(length(trim(plan_path))>0 AND substr(plan_path,1,1)='/'),
    status TEXT NOT NULL CHECK(status IN ('draft','approved','error','complete')),
    timestamp TEXT NOT NULL
);

CREATE TABLE plan_versions (
    version_id TEXT PRIMARY KEY,
    plan_id TEXT NOT NULL,
    plan_kind TEXT NOT NULL DEFAULT 'execution_plans' CHECK(plan_kind='execution_plans'),
    plan_version INTEGER NOT NULL CHECK(plan_version > 0),
    specification TEXT NOT NULL,
    document_hash TEXT NOT NULL DEFAULT '',
    configuration_hash TEXT NOT NULL DEFAULT '',
    requirements TEXT NOT NULL CHECK(json_valid(requirements)),
    configuration_references TEXT NOT NULL CHECK(json_valid(configuration_references)),
    data TEXT NOT NULL CHECK(json_valid(data)),
    created_at TEXT NOT NULL,
    UNIQUE(plan_id,plan_version),
    FOREIGN KEY(plan_kind,plan_id) REFERENCES resources(kind,id) DEFERRABLE INITIALLY DEFERRED
);
