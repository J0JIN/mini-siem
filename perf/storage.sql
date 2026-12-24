-- 저장 상태 점검. 읽기만 한다. 실행 방법과 읽는 법은 docs/PERFORMANCE.md에 있다.

SELECT '1. 테이블' AS title;
SELECT table, count() AS active_parts, uniqExact(partition) AS partitions, sum(rows) AS total_rows,
	formatReadableSize(sum(bytes_on_disk)) AS disk,
	round(sum(data_compressed_bytes) / sum(rows), 1) AS compressed_bytes_per_row,
	round(sum(data_uncompressed_bytes) / sum(rows), 1) AS raw_bytes_per_row,
	round(sum(bytes_on_disk) / sum(rows), 1) AS disk_bytes_per_row
FROM system.parts
WHERE active AND rows > 0 AND database = currentDatabase() AND table IN ('events', 'events_per_minute')
GROUP BY table ORDER BY table;

SELECT '2. 진행 중인 merge와 끝나지 않은 mutation (없으면 0)' AS title;
SELECT (SELECT count() FROM system.merges WHERE database = currentDatabase()) AS merges,
	(SELECT count() FROM system.mutations WHERE database = currentDatabase() AND NOT is_done) AS mutations;
SELECT table, partition_id, num_parts, round(elapsed, 1) AS seconds, round(progress * 100) AS percent,
	formatReadableSize(total_size_bytes_compressed) AS size, formatReadableSize(memory_usage) AS memory
FROM system.merges WHERE database = currentDatabase() ORDER BY elapsed DESC;

SELECT '3. partition' AS title;
SELECT table, partition, count() AS active_parts, sum(rows) AS total_rows, sum(marks) AS marks,
	formatReadableSize(sum(bytes_on_disk)) AS disk
FROM system.parts
WHERE active AND rows > 0 AND database = currentDatabase() AND table IN ('events', 'events_per_minute')
GROUP BY table, partition ORDER BY table, partition;

SELECT '4. 최근 15분의 읽기 쿼리. 모양이 같은 것끼리 묶어 느린 순서로' AS title;
SELECT count() AS runs, round(quantile(0.95)(query_duration_ms)) AS p95_ms, max(read_rows) AS max_rows,
	formatReadableSize(max(read_bytes)) AS max_read,
	max(ProfileEvents['SelectedMarks']) AS max_granules, max(ProfileEvents['SelectedMarksTotal']) AS of_granules,
	formatReadableSize(max(memory_usage)) AS max_memory,
	-- 값을 뺀 모양만 보인다. 이벤트의 값은 나오지 않는다.
	substring(extract(replaceRegexpAll(any(normalizeQuery(query)), '\\s+', ' '), 'FROM events.*'), 1, 400) AS shape
FROM system.query_log
WHERE event_date >= yesterday() AND event_time > now() - INTERVAL 15 MINUTE AND type = 'QueryFinish'
	AND query_kind = 'Select' AND has(databases, currentDatabase())
	AND hasAny(tables, [currentDatabase() || '.events', currentDatabase() || '.events_per_minute'])
GROUP BY normalized_query_hash ORDER BY p95_ms DESC LIMIT 50
FORMAT Vertical;
