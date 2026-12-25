-- 기본값이 상수라 있던 행을 다시 쓰지 않는다. NOT VALID가 없으면 제약을 확인하느라 alerts를 모두 읽는 동안 조회까지 막힌다.
-- 있던 행은 모두 빈 문자열이고, 새로 쓰는 값은 NOT VALID여도 확인한다.
ALTER TABLE alerts ADD COLUMN assignee text NOT NULL DEFAULT '',
    ADD CONSTRAINT alerts_assignee_check CHECK (octet_length(assignee) <= 200) NOT VALID;

-- alerts의 열로 두지 않아 메모끼리, 그리고 worker나 상태 변경과 서로 덮어쓰지 않는다.
CREATE TABLE alert_notes (
    id         bigint GENERATED ALWAYS AS IDENTITY,
    alert_id   uuid NOT NULL REFERENCES alerts ON DELETE CASCADE,
    body       text NOT NULL CHECK (octet_length(body) BETWEEN 1 AND 4096),
    created_at timestamptz NOT NULL,
    PRIMARY KEY (alert_id, id)
);
