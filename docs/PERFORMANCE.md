# 성능 측정과 저장 상태 점검

1,000만 건을 넣고 [목표 성능](../README.md#목표-성능)을 재는 절차다. 적재는 `generator`, 검색과 대시보드의 부하는 [k6](https://grafana.com/docs/k6/latest/)로 하며 둘 다 HTTP API만 쓴다. CI는 아래 명령을 작은 크기로 실행해 동작만 확인하고 성능은 판정하지 않는다.

> [!WARNING]
> 이벤트를 1,000만 건 넘게 넣고 지우지 않는다. 다른 데이터가 없는 DB에서 하고, 디스크에 5GB 이상 여유를 둔다. 저장되는 크기는 약 1GB이고 merge하는 동안 더 쓴다.

## 준비

[빠른 시작](../README.md#빠른-시작)처럼 Compose를 띄운 뒤, 저장소 폴더에서 아래 함수를 셸에 붙여 넣는다. sh 문법이므로 Windows에서는 Git Bash를 쓴다. k6는 설치하지 않고 공식 이미지로 실행한다. 그 전에 같은 셸에서 [계정과 수집 토큰](../README.md#계정과-수집-토큰)의 값을 `MINISIEM_USER`, `MINISIEM_PASSWORD`, `MINISIEM_INGEST_TOKEN` 환경 변수로 지정한다.

```sh
generator() { docker compose exec -T -e MINISIEM_INGEST_TOKEN api generator "$@" </dev/null; }
k6() {
  docker run --rm -i --network "${K6_NETWORK:-minisiem_default}" -e URL="${URL:-http://api:8080}" \
    -e MODE -e DURATION -e VUS -e DETECTIONS -e TARGETS \
    -e MINISIEM_USER -e MINISIEM_PASSWORD -e MINISIEM_INGEST_TOKEN docker.io/grafana/k6:2.4.0 run --no-usage-report - < perf/k6.js
}
storage() {
  docker compose exec -T clickhouse sh -c \
    'clickhouse-client --user "$CLICKHOUSE_USER" --password "$CLICKHOUSE_PASSWORD" -d minisiem --format PrettyCompactMonoBlock' < perf/storage.sql
}
```

이미 떠 있는 API를 잴 때는 함수의 앞부분만 바꾼다. 아래는 같은 호스트의 8080 포트에 API가 있을 때의 예다. `--network host`는 Linux에서 쓴다. Docker Desktop이면 `URL=http://host.docker.internal:8080 K6_NETWORK=bridge`를 k6에 쓰고 generator에는 `127.0.0.1` 주소를 준다. Podman이면 `docker`를 `podman`으로 바꾼다.

```shell
export URL=http://127.0.0.1:8080 K6_NETWORK=host
generator() { go run ./cmd/generator -url "$URL" "$@" </dev/null; }
storage() { docker exec -i <ClickHouse 컨테이너> clickhouse-client --user <계정> --password <비밀번호> -d <database> \
  --format PrettyCompactMonoBlock < perf/storage.sql; }
```

아래 단계는 따로 실행한다. 순서를 지키고 같은 날 끝낸다. `mixed`가 최근 하루의 이벤트를 늘리므로 마지막에 한다.

## 1. 적재

```sh
generator -count "${COUNT:-10000000}" -batch 10000 -range 696h
```

- 이벤트는 최근 29일에 고르게 퍼진다. 보관 기간 30일보다 하루 짧아 측정하는 동안 지워지지 않는다.
- `초당 저장 건수`가 지속 수집률이다. **5,000 이상이고 `accepted`가 `count`와 같아야** 통과다. `재시도 횟수`가 0이 아니면 원인은 `/metrics`의 `minisiem_ingest_requests_total`에서 `result`로 확인한다. 429는 `too_many_requests`다.
- 나눠 넣어도 된다. `COUNT=2000000`으로 줄이고 `-seed`를 1부터 5까지 바꿔 다섯 번 실행한다. 멈춘 실행을 다시 하면 이미 저장된 만큼 더 쌓인다.

## 2. merge가 끝났는지 확인

```sh
storage
```

적재 직후에는 작은 part가 많고 백그라운드 merge가 돌아 검색이 느릴 수 있다. `merges`가 0이고, 1분 간격으로 두 번 실행해 `events`와 `events_per_minute`의 `active_parts`가 그대로면 끝난 것이다. part는 partition마다 하나까지 줄지 않아도 된다. `OPTIMIZE`로 억지로 합치면 실제 운영과 다른 상태를 재게 된다.

나머지 항목은 [저장 상태 읽기](#저장-상태-읽기)에 있다.

## 3. 검색

```sh
MODE=search k6
```

필드 검색 6종과 단어·문구 검색 6종을 섞어 3개씩 동시에 8분 동안 보낸다. 요청마다 검색식의 값과 구간이 다르다. 구간은 지금 끝나는 1일, 7일, 30일(`1d-now`, `7d-now`, `30d-now`)과, 최근 하루를 뺀 과거의 1일, 7일(`1d-past`, `7d-past`)을 같은 횟수로 돌아가며 쓴다.

## 4. 대시보드

```sh
MODE=dashboard k6
```

검색과 같은 다섯 구간을 3개씩 동시에 8분 동안 조회한다.

## 5. 탐지 지연

```sh
MODE=detection k6
```

worker가 떠 있어야 한다. 새 IP로 로그인 실패 8건을 보내고 기본 규칙 "반복 로그인 실패"의 Alert를 기다리기를 8번 되풀이한다. 약 2분 걸린다.

- `detection_delay`는 API가 이벤트를 받은 시각(`ingested_at`)부터 Alert의 `created_at`까지다. 저장이 끝난 시각보다 조금 이르게 세므로 실제보다 짧게 나오지 않는다. 앞은 API, 뒤는 PostgreSQL의 시계라 두 호스트의 시각이 다르면 틀린다.
- `detection_seen`은 보내기 전부터 Alert가 조회될 때까지를 k6의 시계로만 잰 값이다. 확인 간격 때문에 0.5초쯤 길다. 두 값이 몇 초 넘게 다르면 시계가 어긋난 것이다. 둘 다 30초를 넘지 않아야 통과다.

## 6. 수집과 검색이 겹칠 때

```sh
generator -count "${MIXED_COUNT:-2970000}" -batch 10000 -rate "${RATE:-5500}" -range 24h -seed 101 &
MODE=mixed k6
wait $!
```

초당 5,500건씩 9분 동안 넣으면서 검색 2개와 대시보드 1개를 함께 8분 동안 보낸다. `ingest_rate`는 그동안 API가 실제로 저장한 초당 건수다. 목표보다 10% 빠르게 넣어 5,000건을 유지하는지 본다.

수집 중의 탐지 지연은 `MIXED_COUNT=1650000`(5분)으로 줄이고 `MODE=mixed`를 `MODE=detection`으로 바꿔 잰다. `mixed`와는 함께 돌리지 않는다. 검색 자리를 다 써서 429가 날 수 있다.

## 결과 읽기

| 목표 | k6의 기준 |
|---|---|
| 필드 검색 p95 2초 | `http_req_duration{kind:field,range:...}` |
| 단어 검색 p95 3초 | `http_req_duration{kind:word,range:...}` |
| 대시보드 p95 2초 | `http_req_duration{kind:dashboard,range:...}` |
| 탐지 지연 30초 | `detection_delay`, `detection_seen`의 최댓값 |
| 겹친 부하의 수집 5,000건/초 | `ingest_rate` |
| 429 없음, 실패 없음 | `busy`, `failed`가 0 |
| 이벤트가 나옴 | `found{query:...}` 99% 초과 |
| 표본이 충분함 | `samples{...}`가 구간마다 50 이상, `detection`은 `DETECTIONS`와 같음 |

- 하나라도 넘기면 `✗`가 붙고 종료 코드가 99다. p95는 구간마다 따로 판정한다. 합쳐서 구하면 느린 구간이 묻힌다.
- `samples`만 모자라면 `DURATION`을 늘린다. `mixed`에서는 `MIXED_COUNT`도 `5500 × (DURATION + 60)`으로 늘린다.
- 429와 실패의 이유는 `level=error` 줄에 나온다. 429가 있으면 화면을 열어 둔 브라우저처럼 같은 API를 쓰는 다른 요청이 없는지 본다.
- 결과에는 CPU, RAM, 디스크, ClickHouse의 메모리 상한, 커밋, 건수, `VUS`, `DURATION`을 함께 적는다.

| 변수 | 기본값 | 설명 |
|---|---|---|
| `VUS` | 3 | 동시 요청 수. API가 검색과 대시보드를 동시에 3개까지만 실행하므로 3이 최대다. 한 사람이 쓸 때의 값은 `VUS=1`로 잰다. `mixed`는 2 이상이다 |
| `DURATION` | 480 | `search`, `dashboard`, `mixed`의 시간(초) |
| `DETECTIONS` | 8 | `detection`의 횟수 |
| `TARGETS` | | `off`면 시간과 처리량을 판정하지 않는다. 429, 실패, 표본이나 결과가 하나도 없는 항목은 그대로 실패다 |

작은 크기로 동작만 보려면 `export COUNT=20000 MIXED_COUNT=60000 RATE=2000 DURATION=10 DETECTIONS=1 TARGETS=off`를 먼저 실행한다. 되돌리려면 새 셸을 연다.

## 저장 상태 읽기

`storage`는 [perf/storage.sql](../perf/storage.sql)의 읽기 쿼리만 실행한다.

| 항목 | 볼 것 |
|---|---|
| 1. 테이블 | 활성 part 수, 압축된 이벤트 한 건의 크기(`compressed_bytes_per_row`는 컬럼만, `disk_bytes_per_row`는 인덱스까지) |
| 2. merge | 지금 실행 중인 merge와 진행률. 끝나지 않은 mutation |
| 3. partition | 날짜마다 part 수, 행, mark, 크기. 한 partition의 part가 계속 늘면 merge가 수집을 따라가지 못하는 것이다 |
| 4. 읽기 쿼리 | 최근 15분의 검색, 대시보드, 규칙 평가와 수집의 중복 확인(`candidates`가 있는 것) 중 느린 50종류. `max_rows`는 읽은 행, `max_granules`는 읽은 granule, `of_granules`는 그 기간의 전체다. 둘이 같으면 인덱스가 거른 것이 없다. 쿼리 기록은 최대 8초쯤 늦게 보인다 |

30일이 지난 이벤트는 ClickHouse가 백그라운드에서 지운다. 날짜 하나의 이벤트가 모두 만료되면 partition째 지우므로, 만료된 이벤트가 하루쯤 더 남아 있을 수 있다. 30일보다 오래된 partition이 이틀 넘게 남아 있으면 `system.part_log`나 서버 로그에서 원인을 찾는다.

## 측정 결과

2026-12-24, 커밋 `696063d`. 위의 순서와 기본값(`VUS=3`, `DURATION=480`)대로 한 번 쟀다. **단독 부하에서는 목표를 모두 만족했고, 초당 5,500건을 넣으면서 최근 30일을 조회하면 필드 검색과 대시보드가 목표 2초를 넘었다.**

| 환경 | |
|---|---|
| CPU, RAM, 디스크 | Intel N100 4코어, 16GB, NVMe SSD. README가 가정한 8코어의 절반이다 |
| 실행 | Rocky Linux 9.5, Podman. API, worker, ClickHouse 26.6.8(컨테이너 메모리 6GB), PostgreSQL 18.4, 부하 도구가 모두 한 서버 |
| 이벤트 | `generator`의 데모 이벤트. 압축 전 약 648바이트, 디스크에서 약 102바이트(인덱스 포함) |

### 단독 부하 (1,000만 건)

| 항목 | 목표 | 결과 |
|---|---|---|
| 수집 | 5,000건/초 | 36,709건/초. 재시도와 거부 0 |
| 필드 검색 p95 | 2초 | 1일 0.34초, 7일 0.87초, 30일 1.81초 |
| 단어 검색 p95 | 3초 | 1일 0.32초, 7일 0.82초, 30일 1.77초 |
| 대시보드 p95 | 2초 | 1일 0.23초, 7일 0.55초, 30일 1.63초 |
| 탐지 지연 최댓값(8회) | 30초 | 14.8초. `detection_seen`은 15.1초 |

1일과 7일은 최근 구간과 과거 구간 중 느린 쪽이다. 검색 2,764번과 대시보드 2,835번에서 429와 실패는 없었다.

### 수집과 겹친 부하 (1,000만 건에서 시작해 초당 5,500건씩 추가)

| 항목 | 목표 | 결과 |
|---|---|---|
| 수집 | 5,000건/초 | 5,479건/초 |
| 필드 검색 p95 | 2초 | 1일 0.90초, 7일 1.33초, **30일 2.55초(미달)** |
| 단어 검색 p95 | 3초 | 1일 0.76초, 7일 1.21초, 30일 2.52초 |
| 대시보드 p95 | 2초 | 1일 0.61초, 7일 1.06초, **30일 2.44초(미달)** |
| 탐지 지연 최댓값(8회). 검색과 대시보드 없이 수집만 겹침 | 30초 | 13.2초. `detection_seen`은 13.6초 |

여기서도 1일과 7일은 느린 쪽이고, 모두 최근 구간이다. 429와 실패는 없었다. 최근 하루에 이벤트가 몰리고 전체도 1,297만 건까지 늘어, 단독 부하와는 데이터의 양과 분포도 다르다. 탐지 지연은 1,297만 건에서 1,462만 건으로 늘어나는 동안 쟀다.

### 저장 상태

| 시점 | `events`의 part | 날짜 하나의 최대 part | 진행 중 merge | 디스크 |
|---|---|---|---|---|
| 1,000만 건 적재 뒤 | 130개(30일) | 5개 | 0 | 974MiB |
| 겹친 부하까지 마친 1,462만 건 | 133개(30일) | 8개 | 0 | 1.36GiB |

- **merge:** 수집을 따라갔다. part가 쌓이지 않았다.
- **granule:** 데모 이벤트에는 같은 값이 고르게 많아 인덱스가 거르는 것이 적다. 30일 구간의 1,333개 중 대시보드의 상위 항목 집계와 대부분의 필드 검색은 전부, `source_type` 조건이 있는 필드 검색은 656개를 읽었다. 단어 검색은 가장 느린 것이 1,210개, 단어 두 개를 찾는 것이 656개였다. 드문 값을 찾는 검색은 재지 않았다.
- **메모리:** 기록된 읽기 쿼리 하나는 최대 약 51MiB였다. 컨테이너의 최대는 ClickHouse 3.9GB, API 440MB, worker 15MB였다(10초 간격).
- **그 밖:** 위 절차와 따로 1,462만 건에서 부하 없이 잰 응답 시간은 Alert 상세가 5번에 최대 71ms, `/metrics`가 3번에 최대 5ms였다.

### 읽을 때 주의할 것

- 단독 부하에서도 30일 필드 검색은 목표까지 여유가 약 10%다. 데이터가 늘면 읽는 양도 늘어 목표를 넘을 수 있다.
- 데모 이벤트는 사용자와 IP의 종류가 적다. 고유한 사용자가 많으면 대시보드가 느려진다. 개발 중 같은 서버에서 1,000만 건을 10일 치로 넣고 8번씩 잰 30일 대시보드의 최댓값은 사용자 5천 명일 때 2.06초, 사용자 이름의 절반이 고유할 때 3.7초로 목표 2초를 넘었다. p95가 아니고 데이터도 달라 위 표와 바로 비교할 수는 없다.
- 한 번 잰 값이다. 8코어 환경과 Docker Desktop에서는 재지 않았다.

## 정리

측정한 데이터는 [초기화](../README.md#종료와-초기화)로 지운다. 규칙과 Alert도 함께 지워진다.
