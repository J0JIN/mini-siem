-- 누가 무엇을 바꿨는지 덧붙이기만 한다. 규칙이나 계정을 지워도 남아야 하므로 외래 키를 걸지 않는다.
CREATE TABLE audit_log (
    id     bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    at     timestamptz NOT NULL,
    -- 계정의 이름이나 internal/metastore의 AdminCommand다. 없는 아이디로 실패한 로그인만 NULL이다.
    actor  text CHECK (octet_length(actor) BETWEEN 1 AND 64),
    action text NOT NULL CHECK (octet_length(action) BETWEEN 1 AND 64),
    target text NOT NULL CHECK (octet_length(target) <= 64), -- 규칙과 Alert의 id, 계정과 토큰의 이름
    -- 가장 큰 것은 모든 글자가 제어 문자인 규칙을 통째로 바꿀 때의 약 106KB다.
    detail jsonb NOT NULL CHECK (octet_length(detail::text) <= 131072),
    CHECK (actor IS NOT NULL OR action = 'login.failed')
);
CREATE INDEX audit_log_at_id ON audit_log (at, id);
