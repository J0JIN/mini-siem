-- 길이 제한은 모두 UTF-8 바이트 기준이며 internal/metastore의 검증과 같은 값이다.
CREATE TABLE rules (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name             text NOT NULL CHECK (octet_length(name) BETWEEN 1 AND 200),
    description      text NOT NULL CHECK (octet_length(description) <= 4096),
    enabled          boolean NOT NULL,
    query            text NOT NULL CHECK (octet_length(query) BETWEEN 1 AND 4096),
    window_seconds   integer NOT NULL CHECK (window_seconds > 0),
    threshold        integer NOT NULL CHECK (threshold > 0),
    group_by         text NOT NULL CHECK (octet_length(group_by) <= 200), -- 빈 문자열이면 그룹을 나누지 않는다.
    severity         smallint NOT NULL CHECK (severity BETWEEN 1 AND 5),
    cooldown_seconds integer NOT NULL CHECK (cooldown_seconds > 0),
    schedule_seconds integer NOT NULL CHECK (schedule_seconds > 0),
    next_run_at      timestamptz NOT NULL,
    lease_token      uuid,
    lease_expires_at timestamptz,
    created_at       timestamptz NOT NULL,
    updated_at       timestamptz NOT NULL,
    CHECK ((lease_token IS NULL) = (lease_expires_at IS NULL))
);

CREATE TABLE alerts (
    id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    -- 규칙을 지워도 Alert는 남아야 하므로 외래 키를 걸지 않는다.
    rule_id            uuid NOT NULL,
    rule_name          text NOT NULL CHECK (octet_length(rule_name) BETWEEN 1 AND 200),
    severity           smallint NOT NULL CHECK (severity BETWEEN 1 AND 5),
    status             text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'investigating', 'closed')),
    group_key          text NOT NULL CHECK (octet_length(group_key) <= 2048), -- btree 항목은 약 2,700바이트까지다.
    -- 같은 규칙과 그룹에서 몇 번째 억제 구간인지 센다. 구간 하나에 Alert 하나만 있도록 아래 고유 제약이 막는다.
    episode            integer NOT NULL CHECK (episode > 0),
    title              text NOT NULL CHECK (octet_length(title) BETWEEN 1 AND 4096),
    summary            text NOT NULL CHECK (octet_length(summary) <= 4096),
    first_seen         timestamptz NOT NULL,
    last_seen          timestamptz NOT NULL,
    event_count        bigint NOT NULL CHECK (event_count > 0),
    evidence_event_ids uuid[] NOT NULL CHECK (cardinality(evidence_event_ids) <= 100),
    created_at         timestamptz NOT NULL,
    updated_at         timestamptz NOT NULL,
    CHECK (first_seen <= last_seen),
    UNIQUE (rule_id, group_key, episode)
);
CREATE INDEX alerts_created_at_id ON alerts (created_at, id);

CREATE TABLE rule_runs (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    rule_id     uuid NOT NULL REFERENCES rules ON DELETE CASCADE,
    started_at  timestamptz NOT NULL,
    finished_at timestamptz NOT NULL,
    -- 빈 문자열이면 성공이다. 접속 정보, SQL, 입력값이 들어가지 못하도록 짧은 분류만 받는다.
    error_code  text NOT NULL CHECK (error_code ~ '^[A-Za-z0-9_:]{0,64}$')
);
CREATE INDEX rule_runs_rule_id_id ON rule_runs (rule_id, id);
