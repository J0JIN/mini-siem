-- Overview용 분 단위 집계. events와 같은 기간만 보관해야 두 테이블의 건수가 맞는다.
CREATE TABLE IF NOT EXISTS events_per_minute
(
	tenant_id   LowCardinality(String),
	minute      DateTime('UTC'),
	source_type LowCardinality(String),
	severity    UInt8,
	events      SimpleAggregateFunction(sum, UInt64)
)
ENGINE = AggregatingMergeTree
PARTITION BY toYYYYMMDD(minute)
ORDER BY (tenant_id, minute, source_type, severity)
TTL minute + INTERVAL 30 DAY DELETE
SETTINGS ttl_only_drop_parts = 1
