# MiniSIEM 프로젝트 명세

## 1. 프로젝트 개요

### 1.1 목적

MiniSIEM은 보안 로그의 수집, 검색, 시각화, 규칙 기반 탐지를 직접 구현하며 SIEM의 핵심 구조를 학습하기 위한 로컬 프로토타입이다.

사용자는 다음 질문에 답할 수 있어야 한다.

- 지금 어떤 보안 이벤트가 발생하고 있는가?
- 특정 사용자, IP, 호스트에서 무슨 일이 있었는가?
- 반복 로그인 실패처럼 정의한 위험 패턴이 발생했는가?
- 생성된 Alert를 확인하고 상태를 관리할 수 있는가?

### 1.2 대상 사용자

- SIEM 구조를 학습하려는 백엔드 또는 보안 개발자
- 탐지 규칙을 실험하려는 보안 분석가
- 포트폴리오용 보안 데이터 제품을 만드는 개발자

### 1.3 MVP 성공 조건

아래 시나리오가 새 환경에서 재현되면 MVP를 완료한 것으로 본다.

1. 한 명령으로 애플리케이션을 실행한다.
2. 샘플 생성기로 정상 로그인과 로그인 실패 이벤트를 넣는다.
3. Search 화면에서 최근 이벤트와 특정 IP의 이벤트를 찾는다.
4. `5분 동안 동일 IP에서 로그인 실패 5회 이상` 규칙이 Alert를 만든다.
5. Alerts 화면에서 근거 이벤트를 열고 상태를 `investigating`으로 변경한다.
6. Overview 화면의 수치와 차트에 새 이벤트와 Alert가 반영된다.

## 2. 범위

### 2.1 MVP 포함

- HTTP JSON/NDJSON 이벤트 수집
- 이벤트 검증, 정규화, 일괄 저장
- 구조화 필드 검색과 메시지 전문 검색
- 시간 히스토그램 및 필드별 집계
- 파이프 형태의 제한된 검색 DSL
- 임계치/그룹 기반 탐지 규칙 CRUD
- 주기적 규칙 평가와 Alert 중복 억제
- Alert 조회, 상태 변경, 근거 이벤트 연결
- Overview, Search, Alerts, Rules UI
- 데모 이벤트 생성기와 기본 탐지 규칙
- 로컬 실행, 테스트, 초기 데이터 생성 문서

### 2.2 MVP 제외

- Splunk SPL 전체 호환
- Syslog, Windows Event Forwarding, Beats 등 전용 에이전트
- Kafka 기반 스트리밍과 분산 워커
- 클러스터링, 고가용성, 재해 복구
- SSO, RBAC, 멀티 테넌시
- 머신러닝 또는 행위 기반 탐지
- SOAR 자동 대응
- 상용 위협 인텔리전스 연동
- 장기 보관, hot/warm/cold 스토리지 계층

### 2.3 중요한 제약

- MVP는 `localhost`에서 한 명이 사용하는 개발용 도구다.
- 로그인은 있지만 TLS와 역할별 권한(RBAC)이 없으므로 외부 네트워크에 공개하지 않는다.
- 원본 로그에는 비밀번호, 토큰, 개인정보를 넣지 않는 것을 기본으로 한다.
- 검색 DSL은 허용된 필드와 연산자만 SQL로 컴파일하며 raw SQL을 받지 않는다.

## 3. 핵심 사용자 흐름

### 3.1 이벤트 조사

1. 사용자가 Search 화면에서 시간 범위를 선택한다.
2. `source_type=auth severity>=3 "failed password"`를 입력한다.
3. 결과 테이블과 시간별 이벤트 수를 확인한다.
4. 이벤트를 펼쳐 정규화 필드와 원본 JSON을 비교한다.
5. 원하는 필드 값을 클릭해 검색 조건에 추가한다.

### 3.2 탐지 규칙 생성

1. 사용자가 Rules 화면에서 규칙을 추가한다.
2. 검색식, 평가 구간, 임계치, 그룹 필드, 심각도를 입력한다.
3. Preview로 최근 데이터에 규칙을 시험한다.
4. 규칙을 활성화한다.
5. 평가 주기마다 조건을 만족한 그룹에 Alert가 생성된다.

### 3.3 Alert 조사

1. 사용자가 Alerts 화면에서 열린 Alert를 본다.
2. 심각도, 규칙, 그룹 키, 최초/최근 탐지 시각을 확인한다.
3. 근거 이벤트를 Search 화면에서 연다.
4. 상태를 `open`, `investigating`, `closed` 중 하나로 바꾼다.

## 4. 시스템 구조

MVP는 하나의 Go 저장소에서 API와 detection worker를 별도 명령으로 만드는 모듈형 모놀리스다. 배포 단위는 분리하지만 도메인 코드와 데이터 계약은 공유한다.

```text
Browser: jQuery + HTML + CSS
                |
             REST API
                |
          +-----v------+
          | Go API     |  stateless, 수평 확장 가능
          +--+------+--+
             |      |
      events |      | rules / alerts
             v      v
       ClickHouse  PostgreSQL
             ^      |
             |      v
          +--+------+-+
          | Go Worker |  규칙 lease 기반 수평 확장
          +-----------+
```

Docker Compose는 `api`, `worker`, `clickhouse`, `postgres` 서비스를 실행한다. API와 worker는 같은 이미지에서 서로 다른 `cmd`를 실행한다. UI 정적 파일은 `go:embed`로 API 바이너리에 포함한다.

모듈 경계:

- `ingest`: 입력 형식, 검증, 정규화, 일괄 적재
- `search`: DSL 파싱, AST 검증, ClickHouse SQL 컴파일, 집계
- `detection`: 규칙 claim, 평가, 임계치 계산, Alert 중복 억제
- `alerts`: Alert 조회와 워크플로 상태 변경
- `eventstore`: ClickHouse 이벤트 저장/검색 인터페이스
- `metastore`: PostgreSQL 규칙/Alert/worker lease 인터페이스

API는 로컬 상태를 갖지 않는다. 이후 API 인스턴스를 늘려도 같은 ClickHouse와 PostgreSQL을 사용하도록 설계한다. 메시지 브로커는 MVP에 넣지 않지만 `EventSink` 인터페이스로 직접 적재와 broker publish를 교체할 수 있게 한다.

## 5. 이벤트 데이터 모델

### 5.1 정규화 이벤트

| 필드 | 타입 | 필수 | 설명 |
|---|---|---:|---|
| `id` | UUID string | 서버 생성 | 이벤트 식별자 |
| `tenant_id` | string | O | MVP 기본값 `default`, 향후 테넌트 분리 키 |
| `timestamp` | UTC datetime | O | 이벤트 발생 시각 |
| `ingested_at` | UTC datetime | 서버 생성 | 수집 시각 |
| `source_type` | string | O | `auth`, `network`, `endpoint`, `application`, `cloud` 등 |
| `source` | string | O | 로그를 만든 제품 또는 수집 경로 |
| `host` | string |  | 호스트명 |
| `severity` | integer | O | 1 정보, 2 낮음, 3 보통, 4 높음, 5 치명 |
| `category` | string |  | `authentication`, `malware`, `network` 등 |
| `action` | string |  | `success`, `failure`, `blocked`, `allowed` 등 |
| `message` | string | O | 사람이 읽을 수 있는 핵심 메시지 |
| `src_ip` | IPv4/IPv6 string |  | 출발지 IP |
| `dst_ip` | IPv4/IPv6 string |  | 목적지 IP |
| `username` | string |  | 사용자 식별자 |
| `process_name` | string |  | 프로세스명 |
| `event_code` | string |  | 원본 시스템의 이벤트 ID |
| `tags` | string array |  | 검색용 태그 |
| `attributes` | JSON object | O | 정규화되지 않은 검색 대상 필드 |
| `raw` | JSON object | O | 원본 이벤트 |

### 5.2 저장 정책

- 모든 시간은 UTC `DateTime64(3)`로 저장하고 UI에서 로컬 시간대로 표시한다.
- `tenant_id`는 클라이언트 입력을 그대로 신뢰하지 않고 인증 문맥 또는 서버 기본값에서 할당한다.
- 이벤트는 ClickHouse `MergeTree` 테이블에 immutable row로 저장한다.
- 자주 검색하는 필드는 일반 컬럼으로 두고 반복 값이 많은 차원은 `LowCardinality(String)`을 사용한다.
- `attributes`는 ClickHouse `JSON` 타입으로 저장하고, 원문 보존용 `raw`는 압축 가능한 `String`으로 별도 저장한다.
- `message`에는 ClickHouse 26.2 이상에서 GA인 `text` index를 적용한다.
- 일 단위 partition과 쿼리 패턴 기반 `ORDER BY`를 사용한다. 초기 정렬 키는 `(tenant_id, toDate(timestamp), source_type, timestamp, id)`로 시작하고 벤치마크 후 조정한다.
- 기본 보관 기간 30일은 테이블 TTL로 관리한다. 하드 삭제 작업을 애플리케이션 worker가 직접 수행하지 않는다.
- Overview용 분 단위 집계는 materialized view와 `AggregatingMergeTree` 테이블에 저장한다.
- 한 요청당 최대 10,000건, 이벤트 하나당 최대 256KB로 제한한다.
- Go client의 batch insert를 기본으로 사용한다. 작은 insert가 많은 입력은 ClickHouse async insert를 사용하며 성공 응답은 서버 flush 확인 설정을 따른다.
- `idempotency_key`와 이벤트 `id`를 받아 재시도 가능한 API 계약을 제공한다. 완전한 exactly-once는 MVP에서 보장하지 않고 중복률을 벤치마크한다.
- 일부 이벤트가 잘못된 bulk 요청은 `accepted`, `rejected`, 오류 목록을 함께 반환한다.

### 5.3 ClickHouse 물리 설계

- `PARTITION BY toYYYYMMDD(timestamp)`
- `ORDER BY (tenant_id, toDate(timestamp), source_type, timestamp, id)`
- `TTL timestamp + INTERVAL 30 DAY DELETE`
- `message`: 네이티브 `text` index와 소문자 전처리
- `src_ip`, `dst_ip`: `Nullable(IPv6)`
- `severity`: `UInt8`
- `source_type`, `source`, `category`, `action`, `event_code`: `LowCardinality(String)`
- `attributes`: 제한된 dynamic path를 가진 `JSON`
- `raw`: 원본 직렬화 문자열, 전문 검색 대상에서는 제외

ClickHouse의 정렬 키와 보조 인덱스는 B-tree 인덱스처럼 모든 필터를 나열하지 않는다. 실제 상위 검색 패턴, granule scan 수, insert 비용을 측정한 뒤 projection이나 skip index를 추가한다.

## 6. 검색 DSL

### 6.1 설계 원칙

- SPL과 비슷한 감각만 제공하고 호환성을 약속하지 않는다.
- 입력을 파서로 AST로 변환한 후 허용 목록을 검증한다.
- Go parser는 `participle/v2`로 작성하고 검색 AST는 저장소와 독립된 패키지에 둔다.
- 필드명과 연산자를 SQL 문자열에 직접 연결하지 않고 허용된 ClickHouse 식으로 매핑한다.
- 모든 값은 바인드 파라미터로 전달한다.
- 시간 범위는 DSL과 별개인 API 파라미터로 강제할 수 있다.
- 토큰 검색은 `text` index를 사용하는 ClickHouse 검색 함수로 컴파일한다.
- 따옴표 문구 검색은 먼저 토큰 인덱스로 후보 granule을 줄인 뒤 정확한 문구 조건을 적용한다.

### 6.2 MVP 문법

```text
source_type=auth severity>=3 "failed password"
src_ip=10.0.0.8 action=failure
category=authentication | stats count by src_ip
severity>=4 | sort timestamp desc | limit 50
```

지원 항목:

- 일반 텍스트와 따옴표 문구 검색
- `field=value`, `field!=value`
- 숫자/시간 필드의 `>`, `>=`, `<`, `<=`
- 공백 또는 `AND`로 조건 결합
- `| stats count`
- `| stats count by <field>`
- `| sort <field> asc|desc`
- `| limit <1..1000>`

MVP에서 지원하지 않는 항목:

- `OR`, `NOT`, 괄호
- 정규식
- 서브서치와 join
- eval, transaction, lookup
- 임의 함수와 임의 SQL

### 6.3 검색 응답

검색 API는 다음을 한 응답에 포함한다.

- `items`: 페이지의 이벤트 또는 집계 결과
- `total`: 필터와 일치하는 전체 이벤트 수
- `took_ms`: 서버 처리 시간
- `next_cursor`: 다음 페이지 커서
- `histogram`: 시간 구간별 이벤트 수
- `facets`: 심각도, source_type, action 상위 분포

페이지네이션은 깊은 offset 대신 `(timestamp, id)` 기반 커서를 사용한다. 조회 시작/종료 시각과 `tenant_id`는 모든 이벤트 쿼리에 반드시 포함한다.

## 7. 탐지 규칙

### 7.1 규칙 모델

| 필드 | 예시 | 설명 |
|---|---|---|
| `id` | UUID | 규칙 식별자 |
| `name` | Brute force suspected | 이름 |
| `description` | 동일 IP의 반복 로그인 실패 | 설명 |
| `enabled` | true | 활성화 여부 |
| `query` | `category=authentication action=failure` | 검색식 |
| `window_seconds` | 300 | 조회 구간 |
| `threshold` | 5 | Alert 발생 최소 건수 |
| `group_by` | `src_ip` | 개별 임계치를 계산할 필드, 선택 |
| `severity` | 4 | 생성할 Alert의 심각도 |
| `cooldown_seconds` | 600 | 같은 규칙/그룹의 재알림 억제 시간 |
| `schedule_seconds` | 15 | 평가 주기 |

### 7.2 평가 방식

1. worker가 PostgreSQL에서 실행 시각이 된 규칙을 `FOR UPDATE SKIP LOCKED` 방식으로 claim하고 만료 시각이 있는 lease를 기록한다.
2. `[현재 시각 - window, 현재 시각]` 범위로 ClickHouse를 검색한다.
3. `group_by`가 있으면 ClickHouse에서 각 그룹의 이벤트 수를 계산한다.
4. 임계치 이상이면 규칙 ID와 그룹 키로 PostgreSQL의 기존 열린 Alert를 찾는다.
5. cooldown 안이면 트랜잭션 안에서 기존 Alert의 `last_seen`, `count`, 근거를 갱신한다.
6. cooldown 밖이면 dedupe key에 unique constraint를 적용해 새 Alert를 만든다.
7. 성공/실패와 처리 시간을 `rule_runs`에 기록하고 lease를 해제한다.

평가 한 번이 실패해도 다른 규칙은 계속 처리하며 실패 원인을 애플리케이션 로그와 `rule_runs`에 남긴다. worker가 중단되면 lease 만료 후 다른 worker가 규칙을 다시 claim한다.

### 7.3 기본 규칙

- 5분 동안 동일 `src_ip`의 로그인 실패 5회 이상
- 10분 동안 동일 `username`의 서로 다른 `src_ip` 3개 이상
- `severity=5` 이벤트 1건 이상
- 5분 동안 동일 호스트의 악성코드 차단 이벤트 3건 이상

두 번째 규칙의 distinct 집계는 검색 DSL 2단계에서 구현해도 되며, 초기 MVP에서는 비활성 예제로 제공한다.

## 8. Alert 모델

| 필드 | 설명 |
|---|---|
| `id` | Alert UUID |
| `rule_id`, `rule_name` | 발생 규칙 |
| `severity` | 1부터 5 |
| `status` | `open`, `investigating`, `closed` |
| `group_key` | 그룹 필드와 값 |
| `title`, `summary` | 사람이 읽는 설명 |
| `first_seen`, `last_seen` | 탐지 시각 범위 |
| `event_count` | 조건에 포함된 이벤트 수 |
| `evidence_event_ids` | 최근 근거 이벤트 ID, 최대 100개 |
| `created_at`, `updated_at` | 생성/수정 시각 |

Alert는 PostgreSQL에 저장한다. 상태 변경은 별도 API와 트랜잭션으로 처리하며 존재하지 않는 상태 전이는 거부한다.

## 9. API 명세

기본 prefix는 `/api/v1`이다. `/login`과 `/health`를 뺀 모든 경로는 로그인이 필요하고, 수집 경로(`POST /events`, `/events/bulk`)만 로그인 대신 수집 토큰을 받는다.

### 9.1 Events

| Method | Path | 기능 |
|---|---|---|
| `POST` | `/events` | 이벤트 한 건 수집 |
| `POST` | `/events/bulk` | JSON 배열 또는 NDJSON 일괄 수집 |
| `GET` | `/events/{id}` | 이벤트 상세 조회 |
| `POST` | `/events/search` | 검색 및 집계 |

### 9.2 Rules

| Method | Path | 기능 |
|---|---|---|
| `GET` | `/rules` | 규칙 목록 |
| `POST` | `/rules` | 규칙 생성 |
| `GET` | `/rules/{id}` | 규칙 상세 |
| `PUT` | `/rules/{id}` | 규칙 수정 |
| `DELETE` | `/rules/{id}` | 규칙 삭제 |
| `POST` | `/rules/{id}/preview` | 최근 데이터로 평가 미리보기 |
| `POST` | `/rules/{id}/run` | 수동 평가 |

### 9.3 Alerts와 Dashboard

| Method | Path | 기능 |
|---|---|---|
| `GET` | `/alerts` | 필터 가능한 Alert 목록 |
| `GET` | `/alerts/{id}` | Alert와 근거 이벤트 |
| `PATCH` | `/alerts/{id}/status` | 상태 변경 |
| `GET` | `/dashboard/summary` | 핵심 수치, 시계열, 분포 |
| `GET` | `/health` | 프로세스와 DB 상태 |
| `POST` | `/login`, `/logout` | 로그인과 로그아웃 |
| `GET` | `/me` | 지금 사용자 |

오류는 `code`, `message`, `details`, `request_id`를 가진 공통 형식을 사용한다.

## 10. UI 명세

### 10.1 공통 레이아웃

- 좌측 탐색: Overview, Search, Alerts, Rules
- 상단: 현재 시간 범위, 수집 상태, 열린 Alert 수
- 운영 도구처럼 조용하고 밀도 있게 구성
- 상태는 색만으로 표현하지 않고 아이콘과 텍스트를 함께 사용
- 키보드 탐색과 명확한 focus 상태 제공

### 10.2 Overview

- 최근 15분 이벤트 수
- 열린 Alert 수와 심각도별 개수
- 이벤트 발생량 시계열
- 심각도 분포
- 상위 source_type, src_ip, username
- 최근 Alert 목록

### 10.3 Search

- 시간 범위 선택
- 검색 DSL 입력과 실행 버튼
- 검색 시간과 결과 개수
- 시간 히스토그램
- 이벤트 테이블
- 이벤트 상세 drawer: 정규화 필드, 원본 JSON, 관련 검색
- 열 표시/숨김과 페이지 크기 선택

### 10.4 Alerts

- 상태, 심각도, 규칙, 시간 범위 필터
- Alert 목록과 상세 패널
- 근거 이벤트 미리보기
- 상태 변경 컨트롤
- 관련 이벤트 전체 검색으로 이동

### 10.5 Rules

- 활성화 토글, 심각도, 최근 실행 결과
- 규칙 생성/수정 폼
- 검색식, window, threshold, group_by, cooldown 입력
- Preview 결과와 문법 오류 표시
- 삭제 전 확인 dialog

## 11. 백엔드 구조 제안

```text
cmd/
  api/main.go
  worker/main.go
  generator/main.go
  migrate/main.go
internal/
  api/
    router.go
    events.go
    search.go
    rules.go
    alerts.go
    dashboard.go
  event/
    model.go
    validate.go
  ingest/
    normalizer.go
    service.go
  search/
    ast.go
    parser.go
    compiler_clickhouse.go
    service.go
  detection/
    evaluator.go
    runner.go
    dedupe.go
  eventstore/
    store.go
    clickhouse/
  metastore/
    store.go
    postgres/
  platform/
    config/
    httpserver/
    logging/
    metrics/
migrations/
  clickhouse/
  postgres/
web/
```

도메인 패키지가 구체적인 DB driver를 직접 import하지 않게 한다. 인터페이스는 사용하는 패키지 쪽에 작게 정의하며 `eventstore`와 `metastore` 구현만 `clickhouse-go/v2`, `pgx/v5`를 사용한다. `cmd/api`와 `cmd/worker`는 설정과 wiring만 담당한다.

## 12. 프론트엔드 구조 제안

```text
web/
  index.html
  assets/
    css/
      app.css
      table.css
    js/
      api.js
      app.js
      overview.js
      search.js
      alerts.js
      rules.js
      format.js
    vendor/
      jquery.min.js
  tests/
    index.html
    search.test.js
    rules.test.js
```

별도 bundler와 transpiler는 사용하지 않는다. jQuery 파일은 버전을 고정해 저장소에 vendor하고 Go `embed`로 HTML/CSS/JS와 함께 제공한다. `api.js`만 HTTP 호출과 공통 오류를 담당하고 기능별 파일이 각 화면의 DOM 갱신과 이벤트 처리를 소유한다.

검색 결과는 서버 커서 페이지네이션을 사용한다. 브라우저는 현재 페이지와 제한된 차트 데이터만 보관하며 전체 결과를 메모리에 적재하지 않는다. 사용자가 시작한 검색 결과 내보내기만 예외로, 최대 5만 건, 파일 크기로 100MiB까지 브라우저에 모은 뒤 저장한다. 처리 중인 응답의 메모리는 따로 든다. Overview 차트는 MVP에서 CSS bar와 단순 SVG로 구현한다.

## 13. 보안 및 안정성

- 쿼리 파서의 허용 필드/연산자 목록 사용
- SQL 바인드 파라미터 강제
- 수집 payload 크기와 bulk 개수 제한
- JSON 깊이와 문자열 길이 제한
- IP, 날짜, severity 범위 검증
- UI와 API는 same-origin으로 제공하고 불필요한 CORS를 열지 않음
- API 오류에 stack trace나 원본 DB 오류를 노출하지 않음
- 로그에 인증 정보와 민감 필드를 기록하지 않음
- 규칙 평가와 검색에 timeout 및 최대 결과 수 적용
- bulk insert에 backpressure를 적용하고 처리 가능한 동시 요청 수를 제한
- ClickHouse/PostgreSQL connection pool과 query timeout을 각각 설정
- 수집 실패 건수, 검색 지연, 규칙 실행 실패를 `slog`, `/metrics`, health에 노출

실제 네트워크에 배포하는 단계에서는 인증, RBAC, TLS, 감사 로그, 비밀 관리, 데이터 암호화를 별도 필수 항목으로 추가한다.

## 14. 테스트 전략

### Backend

- Go table-driven unit test와 `go test -race`
- 이벤트 스키마의 정상/경계/오류 입력
- bulk 일부 실패 응답
- 검색 DSL parser와 잘못된 문법
- AST에서 ClickHouse SQL로의 안전한 컴파일
- 시간 범위, 전문 검색, 커서 페이지네이션
- 규칙 임계치, 그룹화, cooldown
- 복수 worker의 lease 경쟁과 Alert 중복 방지
- Alert 상태 전이
- 실제 ClickHouse/PostgreSQL container를 사용한 repository와 API 통합 테스트

### Frontend

- QUnit 기반 jQuery 함수와 DOM 동작 테스트
- 검색 loading, empty, error, success 상태
- 이벤트 상세 drawer
- 규칙 폼 검증과 Preview 오류
- Alert 필터와 상태 변경
- 표와 차트에 빈 데이터가 들어올 때의 처리

### End-to-end

- 샘플 이벤트 생성부터 검색까지
- brute-force 샘플로 Alert 생성
- Alert 근거 검색과 상태 변경
- 데스크톱 및 모바일 핵심 화면 smoke test
- k6로 1,000만 건 seed와 지속 bulk insert 부하 측정

## 15. 2단계 확장 방향

MVP 완료 후 실제 SIEM에 가까워지는 순서는 다음과 같다.

1. Kafka 또는 Redpanda로 수집 API와 ClickHouse writer 분리
2. Syslog TCP/UDP, 파일 tail, OpenTelemetry Collector 입력 추가
3. OCSF 또는 ECS 기반 정규화 스키마 도입
4. ClickHouse replicated/distributed table과 다중 node 배포
5. object storage 기반 hot/warm 보관 정책과 archive 구현
6. PostgreSQL 고가용성과 read replica 구성
7. 사용자 인증, RBAC, 감사 로그 추가
8. Sigma 규칙 일부 변환 지원
9. 위협 인텔리전스 indicator matching 추가
10. tenant별 quota, retention, 데이터 격리 추가

확장 시에도 HTTP 이벤트 계약, 정규화 이벤트, 검색 AST, `EventSink`, `EventStore`, `MetaStore` 인터페이스를 유지한다. API와 worker는 같은 소스에서 독립적으로 배포하고 각 계층만 수평 확장한다.
