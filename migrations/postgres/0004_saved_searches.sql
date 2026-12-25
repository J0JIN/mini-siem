-- 길이와 time_range의 값은 internal/metastore의 검증과 같다.
CREATE TABLE saved_searches (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name       text NOT NULL UNIQUE CHECK (octet_length(name) BETWEEN 1 AND 200),
    query      text NOT NULL CHECK (octet_length(query) <= 4096), -- 빈 문자열이면 모든 이벤트다.
    time_range text NOT NULL CHECK (time_range IN ('15m', '1h', '4h', '24h', '7d', '30d', 'custom')),
    from_time  timestamptz,
    to_time    timestamptz,
    created_at timestamptz NOT NULL,
    CHECK ((time_range = 'custom') = (from_time IS NOT NULL) AND (from_time IS NULL) = (to_time IS NULL)),
    CHECK (from_time < to_time)
);
