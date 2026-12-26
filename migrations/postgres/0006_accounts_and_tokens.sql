-- 비밀번호, 세션, 토큰의 원래 값은 어디에도 두지 않는다.
CREATE TABLE users (
    username            text PRIMARY KEY CHECK (octet_length(username) BETWEEN 1 AND 64),
    password_salt       bytea NOT NULL,
    password_iterations integer NOT NULL CHECK (password_iterations > 0),
    password_hash       bytea NOT NULL CHECK (octet_length(password_hash) = 32),
    disabled_at         timestamptz,
    created_at          timestamptz NOT NULL,
    updated_at          timestamptz NOT NULL
);

CREATE TABLE sessions (
    token_hash bytea PRIMARY KEY CHECK (octet_length(token_hash) = 32),
    username   text NOT NULL REFERENCES users ON DELETE CASCADE,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL
);
CREATE INDEX sessions_username_idx ON sessions (username);
CREATE INDEX sessions_expires_at_idx ON sessions (expires_at);

CREATE TABLE ingest_tokens (
    name        text PRIMARY KEY CHECK (octet_length(name) BETWEEN 1 AND 64),
    token_hash  bytea NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
    created_at  timestamptz NOT NULL,
    disabled_at timestamptz
);
