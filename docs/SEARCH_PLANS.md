# 검색 쿼리의 실행 계획

검색 요청 하나는 쿼리 두 개를 차례로 실행한다. 건수 쿼리는 전체 건수, 히스토그램, facet을 한 번의 스캔으로 구하고, 목록 쿼리는 `items`를 읽는다. 건수가 0이면 목록 쿼리는 실행하지 않는다.

## 환경

ClickHouse 26.6.8, `max_threads` 4. 합성 이벤트 200,000건을 30일(실제로는 약 28일)에 고르게 넣고 `OPTIMIZE TABLE events FINAL`로 날짜마다 part 하나로 합쳤다. part 29개, granule 29개다. 시간은 3번 실행한 것 중 가장 짧은 서버 실행 시간이다. 데이터가 작아 성능 목표의 근거로는 쓰지 않는다. 목표는 아래 [1,000만 건 측정](#1000만-건-측정)으로 확인했다.

## 결과

`EXPLAIN indexes = 1`에서 읽기로 한 granule과 `system.query_log`의 측정값이다.

| 검색 | 기간 | 쓰인 인덱스 | granule | 건수 쿼리 읽기 / 메모리 / 시간 | 목록 쿼리 읽기 / 메모리 / 시간 |
|---|---|---|---|---|---|
| (빈 검색식) | 30일 | 없음 | 29/29 | 2.3MiB / 2.8MiB / 25ms | 4.2MiB / 1.9MiB / 12ms |
| (빈 검색식) | 1일 | partition | 2/29 | 0.1MiB / 0.8MiB / 17ms | 0.5MiB / 0.5MiB / 7ms |
| `source_type=auth severity>=3` | 1일 | partition, 정렬 키 | 2/29 | 0.1MiB / 0.9MiB / 18ms | 0.5MiB / 0.6MiB / 7ms |
| `src_ip=10.0.0.8 action=failure` | 30일 | 없음 | 29/29 | 3.8MiB / 0.9MiB / 20ms | 20.5MiB / 12.6MiB / 22ms |
| `failed` | 30일 | `message_text` | 4/29 | 0.3MiB / 1.0MiB / 23ms | 6.0MiB / 13.2MiB / 15ms |
| `"failed password"` | 30일 | `message_text` | 4/29 | 1.3MiB / 1.4MiB / 32ms | 6.0MiB / 13.1MiB / 16ms |
| `category=authentication \| stats count by src_ip` | 30일 | 없음 | 29/29 | 2.5MiB / 2.9MiB / 27ms | 5.2MiB / 7.8MiB / 30ms |
| `attributes.geo.country=KR` | 30일 | 없음 | 29/29 | 20.8MiB / 7.8MiB / 47ms | 11.3MiB / 6.3MiB / 21ms |
| `\| stats count by attributes.session` (값이 모두 다름) | 30일 | 없음 | 29/29 | 2.3MiB / 2.8MiB / 25ms | 20.2MiB / 48.4MiB / 79ms |

- 기간은 partition을 거른다. 정렬 키는 날짜와 `source_type` 다음에 `timestamp`가 오므로, 하루 안에서는 `source_type` 조건이 있어야 더 줄어든다. 이 데이터는 하루가 granule 하나라 차이가 보이지 않는다.
- `src_ip` 같은 일반 필드에는 인덱스가 없어 기간 안의 해당 컬럼을 모두 읽는다.
- 목록 쿼리의 계획에는 `LazilyReadFromMergeTree`가 있다. 정렬에 필요한 컬럼만 먼저 읽고 나머지는 남은 행에서만 읽는다.
- `attributes` 조건은 path 하나를 찾아도 JSON 컬럼을 넓게 읽는다.

단어 검색의 건수 쿼리에서 인덱스 부분은 다음과 같다. `TestTextSearchOnClickHouse`와 `TestSearchLimits`가 두 쿼리 모두 `message_text`를 쓰는지 확인한다.

```text
PrimaryKey
  Keys: tenant_id, timestamp
  Granules: 29/29
Skip
  Name: message_text
  Condition: (mode: All; tokens: ["failed"])
  Parts: 4/29
  Granules: 4/29
```

## OR와 NOT

단어 검색 `hasAllTokens(message, ...)`가 대소문자를 무시하는 것은 실행 계획이 text index의 전처리를 적용할 때뿐이다. `use_skip_indexes`를 끄면 `Failed`가 빠지고, `NOT`에서는 반대로 `Failed`가 결과에 더해진다. 그래서 `OR`와 `NOT` 안의 단어와 문구는 인덱스와 관계없이 맞는 `match(lower(message), ...)`로 찾는다. 이 부분은 인덱스로 범위를 줄이지 못하지만, 바깥에 AND로 이은 단어가 있으면 그 단어의 인덱스를 쓴다.

위 표와 같은 방식으로 다른 합성 이벤트 200,000건(30일, `failed` 5,000건)에서 쟀다. 위 표의 값과 직접 비교할 수 없다.

| 검색 | 쓰인 인덱스 | granule | 건수 쿼리 읽기 / 메모리 / 시간 | 목록 쿼리 읽기 / 메모리 / 시간 |
|---|---|---|---|---|
| `failed` | `message_text` | 2/29 | 0.1MiB / 1.0MiB / 22ms | 0.9MiB / 0.9MiB / 11ms |
| `failed (user7 OR user8)` | `message_text` | 2/29 | 0.7MiB / 1.4MiB / 33ms | 1.3MiB / 0.9MiB / 12ms |
| `failed NOT user7` | `message_text` | 2/29 | 0.8MiB / 1.4MiB / 32ms | 1.3MiB / 1.0MiB / 12ms |
| `"failed password" OR "connection reset"` | 없음 | 29/29 | 11.2MiB / 1.4MiB / 38ms | 18.1MiB / 0.6MiB / 22ms |
| `NOT accepted` | 없음 | 29/29 | 11.2MiB / 1.4MiB / 39ms | 18.1MiB / 0.6MiB / 23ms |
| `NOT src_ip=10.0.0.8` | 없음 | 29/29 | 5.5MiB / 3.9MiB / 26ms | 5.7MiB / 2.9MiB / 13ms |

## 건수 쿼리의 방식

이벤트를 25배로 늘린 500만 행에서 세 방식을 비교했다. `GROUPING SETS`가 가장 빠르고, 한 쿼리라 히스토그램과 facet이 같은 데이터를 센다.

| 방식 | 시간 | 메모리 |
|---|---|---|
| `GROUPING SETS`로 한 번에 | 51ms | 12.8MiB |
| 네 필드의 조합으로 묶은 뒤 다시 묶기 | 252ms | 35.3MiB |
| 쿼리 네 개를 차례로 | 합계 116ms | 각 4~7MiB |

## 집계의 메모리

값이 모두 다른 문자열로 묶으면 메모리 상한 256MiB에서 200만 그룹도 실패했다. 96MiB를 넘으면 디스크를 쓰게 하자(`max_bytes_before_external_group_by`) 500만 그룹이 약 136MiB로 끝났다.

## 1,000만 건 측정

ClickHouse 26.6, 4코어. 합성 이벤트 1,000만 건(7일, 920MiB)에서 검색식마다 10번씩 차례로 요청해 HTTP 요청 전체 시간을 쟀다.

| 검색 | 검색식 | p95 | 목표 |
|---|---|---|---|
| 필드 | 8종 | 430ms | 2초 |
| 단어·문구 | 8종 | 692ms | 3초 |
| 빈 검색식 | 1종 | 500ms | |
| `attributes` 조건 | 2종 | 1,631ms | |
| 집계 | 4종 | 1,381ms | |

`attributes`를 포함한 검색 3개와 500건 수집을 겹쳤을 때는 검색 4,693ms, 수집 144ms였고 오류는 없었다.
