-- 기본값이 상수라 있던 행을 다시 쓰지 않는다.
-- single_alert면서 group_by가 빈 규칙은 제약으로 막지 않는다. 이전 버전으로 되돌리면 새 열을 모른 채 group_by를 비울 수 있다.
ALTER TABLE rules ADD COLUMN single_alert boolean NOT NULL DEFAULT false;
ALTER TABLE alerts ADD COLUMN group_count integer NOT NULL DEFAULT 0, -- 0이면 그룹 하나만 다루는 보통 Alert다.
    ADD COLUMN confirmed_group_count integer NOT NULL DEFAULT 0; -- 상태를 바꾼 사람이 본 그룹 수. 0이면 아직 없다.

-- single_alert인 규칙의 Alert 하나에 모인 그룹이다. 더하기만 하고 빼지 않는다.
CREATE TABLE alert_groups (
    alert_id       uuid NOT NULL REFERENCES alerts ON DELETE CASCADE,
    rule_id        uuid NOT NULL, -- 규칙을 지워도 남으므로 외래 키를 걸지 않는다.
    group_key      text NOT NULL CHECK (octet_length(group_key) BETWEEN 1 AND 2048),
    first_seen     timestamptz NOT NULL,
    last_seen      timestamptz NOT NULL,
    event_count    bigint NOT NULL CHECK (event_count > 0),
    distinct_count bigint NOT NULL DEFAULT 0, -- 서로 다른 값을 세는 규칙에서만 있다.
    added_at       timestamptz NOT NULL, -- 한 Alert에서 뒤의 평가가 더한 그룹은 반드시 더 늦다.
    PRIMARY KEY (alert_id, group_key)
);
CREATE INDEX alert_groups_lookup ON alert_groups (group_key, rule_id, added_at);
