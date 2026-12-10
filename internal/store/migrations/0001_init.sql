-- 0001_init: schema v1 (blueprint P3-02).
--
-- Timestamps are Unix milliseconds in UTC (INTEGER), not driver-specific time
-- text: ordering, retention cutoffs, and day bucketing are plain integer
-- arithmetic and survive any Go time format change. Day buckets
-- (usage_daily.day) are UTC calendar days, YYYY-MM-DD.

CREATE TABLE users (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    username     TEXT    NOT NULL UNIQUE,
    password_phc TEXT    NOT NULL,
    created_at   INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL
);

CREATE TABLE admin_sessions (
    id         TEXT    PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash TEXT    NOT NULL UNIQUE,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    csrf_token TEXT    NOT NULL,
    user_agent TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX admin_sessions_expires_at ON admin_sessions (expires_at);
CREATE INDEX admin_sessions_user_id ON admin_sessions (user_id);

CREATE TABLE request_log (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    trace_id         TEXT    NOT NULL,
    session_id       TEXT    NOT NULL,
    invocation_id    TEXT    NOT NULL,
    model_alias      TEXT    NOT NULL,
    model_id         TEXT    NOT NULL,
    protocol         TEXT    NOT NULL,
    client_version   TEXT    NOT NULL,
    started_at       INTEGER NOT NULL,
    duration_ms      INTEGER NOT NULL DEFAULT 0,
    ttft_ms          INTEGER,
    outcome          TEXT    NOT NULL DEFAULT '',
    error_code       TEXT    NOT NULL DEFAULT '',
    error_detail     TEXT    NOT NULL DEFAULT '',
    prompt_sha256    TEXT    NOT NULL,
    request_payload  TEXT    NOT NULL DEFAULT '',
    response_payload TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX request_log_started_at ON request_log (started_at);
CREATE INDEX request_log_session_id ON request_log (session_id);
CREATE INDEX request_log_model_alias ON request_log (model_alias);
CREATE INDEX request_log_outcome ON request_log (outcome);

CREATE TABLE turns (
    id                    INTEGER PRIMARY KEY AUTOINCREMENT,
    request_id            INTEGER NOT NULL REFERENCES request_log (id) ON DELETE CASCADE,
    iteration             INTEGER NOT NULL,
    llm_duration_ms       INTEGER NOT NULL DEFAULT 0,
    ttft_ms               INTEGER,
    tool_names_json       TEXT    NOT NULL DEFAULT '[]',
    input_tokens          INTEGER NOT NULL DEFAULT 0,
    output_tokens         INTEGER NOT NULL DEFAULT 0,
    cached_tokens         INTEGER NOT NULL DEFAULT 0,
    cache_creation_tokens INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX turns_request_id ON turns (request_id);

CREATE TABLE usage_events (
    id                    INTEGER PRIMARY KEY AUTOINCREMENT,
    ts                    INTEGER NOT NULL,
    model_alias           TEXT    NOT NULL,
    input_tokens          INTEGER NOT NULL DEFAULT 0,
    output_tokens         INTEGER NOT NULL DEFAULT 0,
    cached_tokens         INTEGER NOT NULL DEFAULT 0,
    cache_creation_tokens INTEGER NOT NULL DEFAULT 0,
    provider_cost_micros  INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX usage_events_ts ON usage_events (ts);

-- usage_daily keeps the aggregates of raw events the retention sweep has
-- already deleted; DailyAggregate adds it to the still-raw days so a pruned
-- window never loses or double-counts tokens.
CREATE TABLE usage_daily (
    day                   TEXT    NOT NULL,
    model_alias           TEXT    NOT NULL,
    input_tokens          INTEGER NOT NULL DEFAULT 0,
    output_tokens         INTEGER NOT NULL DEFAULT 0,
    cached_tokens         INTEGER NOT NULL DEFAULT 0,
    cache_creation_tokens INTEGER NOT NULL DEFAULT 0,
    provider_cost_micros  INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (day, model_alias)
);

CREATE TABLE playground_conversations (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    title      TEXT    NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE TABLE playground_messages (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id INTEGER NOT NULL REFERENCES playground_conversations (id) ON DELETE CASCADE,
    role            TEXT    NOT NULL,
    content         TEXT    NOT NULL,
    created_at      INTEGER NOT NULL
);

CREATE INDEX playground_messages_conversation_id ON playground_messages (conversation_id);
