-- Hub database, first version. Tables follow docs/hub-api.md. All times are
-- UTC unix seconds. Leases are columns (lease_expires_at), not a table.

-- Operators and Viewers. Managed only by the host CLI (`squad user`).
CREATE TABLE users (
    id            INTEGER PRIMARY KEY,
    username      TEXT    NOT NULL UNIQUE CHECK (username = lower(username) AND length(username) BETWEEN 1 AND 64),
    password_hash TEXT    NOT NULL,
    role          TEXT    NOT NULL CHECK (role IN ('viewer', 'operator')),
    created_at    INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL
);

-- Browser sessions. Only the SHA-256 of the cookie token is stored.
CREATE TABLE sessions (
    token_hash   TEXT    PRIMARY KEY,
    user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at   INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL
);
CREATE INDEX sessions_user ON sessions(user_id);
CREATE INDEX sessions_expiry ON sessions(expires_at);

-- Append-only configuration history; exactly one row is active. A rollback
-- re-activates an older row, so the history is the audit log (ADR 0003).
CREATE TABLE config_versions (
    version    INTEGER PRIMARY KEY,
    body       TEXT    NOT NULL CHECK (json_valid(body)),
    author     TEXT    NOT NULL,
    note       TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    active     INTEGER NOT NULL DEFAULT 0 CHECK (active IN (0, 1))
);
CREATE UNIQUE INDEX config_versions_one_active ON config_versions(active) WHERE active = 1;

-- Small key/value settings such as the Pause flag (decision 36).
CREATE TABLE settings (
    key        TEXT    PRIMARY KEY,
    value      TEXT    NOT NULL,
    updated_at INTEGER NOT NULL,
    updated_by TEXT    NOT NULL
);

-- One row per Sweep. The Sweep lease is lease_expires_at while running.
CREATE TABLE sweeps (
    id               TEXT    PRIMARY KEY,
    started_at       INTEGER NOT NULL,
    finished_at      INTEGER,
    status           TEXT    NOT NULL CHECK (status IN ('running', 'finished', 'failed', 'abandoned')),
    lease_expires_at INTEGER NOT NULL,
    config_version   INTEGER REFERENCES config_versions(version),
    summary          TEXT    NOT NULL DEFAULT '{}' CHECK (json_valid(summary))
);
-- At most one running Sweep: this is what makes the lease a lock.
CREATE UNIQUE INDEX sweeps_one_running ON sweeps(status) WHERE status = 'running';

-- The Run Ledger. The Ticket claim is the running row for a ticket.
CREATE TABLE runs (
    id               TEXT    PRIMARY KEY,
    sweep_id         TEXT    REFERENCES sweeps(id),
    ticket           TEXT    NOT NULL,
    repo             TEXT    NOT NULL DEFAULT '',
    agent            TEXT    NOT NULL,
    platform         TEXT    NOT NULL,
    model            TEXT    NOT NULL DEFAULT '',
    status           TEXT    NOT NULL CHECK (status IN ('running', 'succeeded', 'failed', 'abandoned', 'cancelled')),
    attempt          INTEGER NOT NULL DEFAULT 1,
    started_at       INTEGER NOT NULL,
    heartbeat_at     INTEGER NOT NULL,
    lease_expires_at INTEGER NOT NULL,
    finished_at      INTEGER,
    exit_code        INTEGER,
    log_path         TEXT    NOT NULL DEFAULT '',
    error            TEXT    NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX runs_one_running_per_ticket ON runs(ticket) WHERE status = 'running';
CREATE INDEX runs_ticket ON runs(ticket, started_at);
CREATE INDEX runs_started ON runs(started_at);

-- Usage per Run. The price table is applied at query time, so prices are not
-- stored here, only the version used for the estimate.
CREATE TABLE run_usage (
    run_id         TEXT    PRIMARY KEY REFERENCES runs(id) ON DELETE CASCADE,
    tokens_in      INTEGER NOT NULL DEFAULT 0,
    tokens_out     INTEGER NOT NULL DEFAULT 0,
    tokens_cached  INTEGER NOT NULL DEFAULT 0,
    usd_estimated  REAL    NOT NULL DEFAULT 0,
    measured       INTEGER NOT NULL DEFAULT 0 CHECK (measured IN (0, 1)),
    price_version  INTEGER
);

-- Free-form activity: card moved, PR commented, needs-human set, and the
-- pre-flight checks recorded during a Sweep.
CREATE TABLE events (
    id       INTEGER PRIMARY KEY AUTOINCREMENT,
    at       INTEGER NOT NULL,
    kind     TEXT    NOT NULL,
    actor    TEXT    NOT NULL,
    sweep_id TEXT,
    run_id   TEXT,
    ticket   TEXT,
    message  TEXT    NOT NULL DEFAULT '',
    data     TEXT    NOT NULL DEFAULT '{}' CHECK (json_valid(data))
);
CREATE INDEX events_at ON events(at);
CREATE INDEX events_kind ON events(kind, at);

-- Monitored repos: pending until pre-flight confirms access and protection.
CREATE TABLE repos (
    id             INTEGER PRIMARY KEY,
    full_name      TEXT    NOT NULL UNIQUE,
    status         TEXT    NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'active', 'blocked')),
    stack          TEXT    NOT NULL DEFAULT '',
    default_branch TEXT    NOT NULL DEFAULT '',
    detail         TEXT    NOT NULL DEFAULT '',
    updated_at     INTEGER NOT NULL
);

-- Editable prices; a new version is a new set of rows.
CREATE TABLE price_table (
    version         INTEGER NOT NULL,
    model           TEXT    NOT NULL,
    usd_per_mtok_in     REAL NOT NULL,
    usd_per_mtok_out    REAL NOT NULL,
    usd_per_mtok_cached REAL NOT NULL DEFAULT 0,
    created_at      INTEGER NOT NULL,
    PRIMARY KEY (version, model)
);
