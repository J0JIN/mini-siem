-- 정규화 이벤트. 보관 기간은 internal/event의 Retention과 같아야 한다.
CREATE TABLE IF NOT EXISTS events
(
	id           UUID,
	tenant_id    LowCardinality(String),
	timestamp    DateTime64(3, 'UTC'),
	ingested_at  DateTime64(3, 'UTC'),
	source_type  LowCardinality(String),
	source       LowCardinality(String),
	host         String,
	severity     UInt8,
	category     LowCardinality(String),
	action       LowCardinality(String),
	message      String,
	src_ip       Nullable(IPv6),
	dst_ip       Nullable(IPv6),
	username     String,
	process_name String,
	event_code   LowCardinality(String),
	tags         Array(String),
	-- 한도를 넘는 path도 버려지지 않고 공유 영역에 저장된다.
	attributes   JSON(max_dynamic_paths = 256),
	raw          String CODEC(ZSTD(3)),

	INDEX message_text message TYPE text(tokenizer = 'splitByNonAlpha', preprocessor = lower(message))
)
ENGINE = MergeTree
PARTITION BY toYYYYMMDD(timestamp)
ORDER BY (tenant_id, toDate(timestamp), source_type, timestamp, id)
TTL timestamp + INTERVAL 30 DAY DELETE
-- 행 단위로 part를 다시 쓰지 않고, 모든 행이 만료된 part만 통째로 지운다.
SETTINGS ttl_only_drop_parts = 1
