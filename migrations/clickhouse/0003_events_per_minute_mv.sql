-- 생성 이후에 들어온 이벤트만 집계한다. 병합 전에는 같은 키가 여러 행이므로 조회할 때 sum(events)를 쓴다.
CREATE MATERIALIZED VIEW IF NOT EXISTS events_per_minute_mv TO events_per_minute AS
SELECT
	tenant_id,
	toStartOfMinute(timestamp) AS minute,
	source_type,
	severity,
	count() AS events
FROM events
GROUP BY tenant_id, minute, source_type, severity
