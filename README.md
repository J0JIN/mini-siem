# MiniSIEM

Splunk의 핵심 경험을 작은 범위로 재구성하는 학습용 SIEM 프로토타입이다.

첫 버전의 목표는 아래 흐름을 한 대의 개발 PC에서 끝까지 동작시키되, 수집량이 늘면 API와 worker를 수평 확장할 수 있게 만드는 것이다.

```mermaid
flowchart LR
    A[로그 발생기 / HTTP Client] -->|JSON 또는 NDJSON| B[수집 API]
    B --> C[정규화 및 검증]
    C --> D[(ClickHouse)]
    D --> E[검색 API]
    D --> F[탐지 Worker]
    F --> P[(PostgreSQL)]
    P --> H[Alert]
    E --> G[jQuery 웹 UI]
    H --> G
```

## MVP 한 줄 정의

보안 이벤트를 수집하고, Splunk처럼 검색하며, 임계치 기반 탐지 규칙으로 Alert를 만드는 로컬 웹 애플리케이션.

## 핵심 범위

- JSON/NDJSON 이벤트 단건 및 일괄 수집
- 공통 이벤트 스키마로 정규화
- 시간 범위, 필드, 전문 검색
- 제한된 파이프형 검색 문법
- 임계치 기반 탐지 규칙과 Alert 생성
- Overview, Search, Alerts, Rules 화면
- 데모용 보안 로그 생성기

SPL 전체 호환, 에이전트 설치, 분산 메시지 브로커, 머신러닝 탐지, 멀티 테넌시 UI는 MVP 범위가 아니다. 데이터 모델에는 `tenant_id`를 포함해 이후 확장 경로를 남긴다.

## 추천 기술 스택

| 영역 | 선택 | 선택 이유 |
|---|---|---|
| Backend | Go 1.26.5, `net/http`, `log/slog` | 적은 런타임 의존성과 동시성, 단일 바이너리 배포 |
| Event store | ClickHouse 26.6, `clickhouse-go/v2` | 대량 이벤트 적재, 컬럼 집계, 네이티브 text index |
| Metadata store | PostgreSQL 18.4, `pgx/v5` | 규칙, Alert 상태, 저장 검색 등 트랜잭션 데이터 |
| Query DSL | `participle/v2` + 자체 AST/compiler | 문자열 치환 없이 검증된 ClickHouse SQL 생성 |
| Detection | 별도 Go worker 명령 | API와 독립적으로 규칙 평가 인스턴스 확장 |
| Frontend | jQuery 4.0.0, HTML, CSS | Node 빌드 없이 조사 기능 중심 화면 구현 |
| Static delivery | Go `embed` | HTML/CSS/JS를 API 바이너리에 포함 |
| Test | `go test`, QUnit, Playwright, k6 | 패키지, 브라우저 흐름, 대량 적재 검증 |
| Local runtime | Docker Compose | API, worker, ClickHouse, PostgreSQL을 재현 가능하게 관리 |

이벤트와 메타데이터를 처음부터 분리한다. ClickHouse에는 수정하지 않는 이벤트와 집계를 저장하고 PostgreSQL에는 상태 변경과 트랜잭션이 필요한 규칙, Alert, worker 실행 이력을 저장한다. 초기에는 브로커 없이 ClickHouse batch/async insert를 사용하고, 폭주 흡수나 재처리가 필요해질 때 `EventSink` 인터페이스 뒤에 Kafka 또는 Redpanda를 추가한다.

## 목표 성능

개발 PC와 1,000만 건의 데모 이벤트를 기준으로 측정한다.

- 지속 일괄 수집: 초당 5,000건 이상
- 일반 필드 검색: p95 2초 이하
- text index 토큰 검색: p95 3초 이하
- 대시보드 조회: p95 2초 이하
- 탐지 지연: 이벤트 수집 후 30초 이하
- 기본 보관 기간: 30일, ClickHouse TTL로 관리
- API 인스턴스가 2개 이상이어도 중복 Alert 방지

수치는 최소 8코어, RAM 16GB, SSD 개발 환경을 가정한 프로토타입 측정 목표이며 하드웨어와 이벤트 크기를 결과에 함께 기록한다.

## 실행

Docker Compose로 DB, migration, API, worker를 한 번에 실행한다. 전에 이 Compose를 실행한 적이 있으면 [이전 구성에서 옮기기](#이전-구성에서-옮기기)를 먼저 한다. 옛 컨테이너가 남아 있으면 외부에 열린 포트도 그대로 남는다.

```sh
docker compose up -d --build --wait
curl http://127.0.0.1:8080/api/v1/health
docker compose down      # 종료. 데이터까지 지우려면 -v를 붙인다.
```

- 화면은 <http://127.0.0.1:8080>이다. 인증이 없으므로 모든 포트는 `127.0.0.1`에만 게시한다. 외부에 공개하지 않는다.
- `health`는 두 DB가 준비되면 200, 하나라도 준비되지 않으면 API가 응답하면서 503과 `components`별 상태를 준다.
- DB 비밀번호의 로컬 기본값은 `minisiem`이다. `CLICKHOUSE_PASSWORD`, `POSTGRES_PASSWORD` 환경 변수나 `.env`로 바꾼다. DSN에 그대로 들어가므로 영문자와 숫자만 쓴다.
- PostgreSQL 비밀번호는 볼륨을 처음 만들 때만 적용된다. 이후에는 DB에서 직접 바꾸거나 볼륨을 새로 만든다.
- Docker Engine 28.0.0 이상을 쓴다. [이전 버전에서는](https://docs.docker.com/engine/network/port-publishing/) 같은 L2 네트워크의 다른 장비가 `127.0.0.1`에 게시한 포트에 접근할 수 있다.
- 모든 worktree와 clone이 `minisiem` 프로젝트의 컨테이너와 볼륨을 함께 쓴다. 한쪽에서 `down -v`를 실행하면 공용 데이터가 지워진다. 분리하려면 모든 명령에 `-p <작업 이름>`을 붙인다. 호스트 포트가 같아 동시에 띄울 수는 없다.

### 이전 구성에서 옮기기

포트 제한과 계정 변경은 컨테이너를 다시 만들어야 적용된다. 프로젝트 이름이 폴더 이름에서 `minisiem`으로 바뀌었으므로 이전 이름을 먼저 확인한다.

```sh
docker compose ls -a    # 컨테이너가 남아 있는 프로젝트
docker volume ls        # 컨테이너를 이미 내렸으면 볼륨 이름의 앞부분(<이전 이름>_clickhouse-data)으로 확인
```

**데이터가 필요 없으면** 이전 컨테이너를 내리고 새로 시작한다. 새 프로젝트는 새 볼륨을 쓰고 이전 볼륨은 남는다.

```sh
docker compose -p <이전 이름> down
docker compose up -d --build --wait --remove-orphans
```

**데이터를 유지하려면** 이전 이름을 계속 쓴다. 이후 모든 명령에도 같은 `-p`를 붙인다.

```sh
docker compose -p <이전 이름> up -d --build --wait --remove-orphans
```

- PostgreSQL은 볼륨을 만들 때의 비밀번호를 그대로 쓴다. 이전 구성의 비밀번호는 `minisiem`이다.
- PostgreSQL 볼륨 경로를 고친 커밋 `ab10e0b`보다 오래된 구성에서는 PostgreSQL 18 이미지가 시작 단계에서 멈춰 볼륨에 데이터가 저장되지 않았다. 이 경우 PostgreSQL은 빈 상태로 시작한다.
- 이전 구성에서 `cmd/migrate`를 `default` 사용자로 실행했다면, 집계 뷰가 이제 없는 `default` 권한으로 동작해 이벤트 저장이 실패할 수 있다. 위 명령 뒤에 뷰의 실행 사용자를 바꾼다. 이 절차는 문서와 소스로만 확인했고 실제로 실행해 보지는 않았다.

```sh
docker compose -p <이전 이름> exec clickhouse sh -c \
  'clickhouse-client --user "$CLICKHOUSE_USER" --password "$CLICKHOUSE_PASSWORD" -d minisiem -q "ALTER TABLE events_per_minute_mv MODIFY DEFINER = minisiem SQL SECURITY DEFINER"'
```

### 503이 계속될 때

`docker compose logs api`에서 `health check failed`의 `cause`를 본다.

| `cause` | 의미 |
|---|---|
| `sqlstate:28P01` | PostgreSQL 비밀번호 불일치. 볼륨을 만들 때의 비밀번호로 되돌리거나 `docker compose exec postgres psql -U minisiem -c '\password'`로 바꾼다 |
| `clickhouse:516` | ClickHouse 계정 또는 비밀번호 불일치. `up`을 다시 실행해 같은 값으로 컨테이너를 만든다 |
| `connect`, `timeout` | DB가 꺼져 있거나 응답하지 않음, 또는 DSN의 주소나 포트가 틀림. `docker compose ps -a`와 DSN을 확인한다 |

### API 직접 실행

`go run`은 `.env`를 읽지 않으므로 환경 변수를 직접 지정한다. 아래는 Compose DB에 기본 비밀번호로 접속하는 예다. PowerShell에서는 `$env:이름 = "값"`으로 지정한다.

```sh
docker compose stop api    # 8080 포트를 비운다
export CLICKHOUSE_DSN='clickhouse://minisiem:minisiem@127.0.0.1:9000/minisiem'
export POSTGRES_DSN='postgres://minisiem:minisiem@127.0.0.1:5432/minisiem?sslmode=disable'
go run ./cmd/api
```

기본 주소는 `127.0.0.1:8080`이고 `HTTP_ADDR`로 바꾼다.

## 문서

- [프로젝트 상세 명세](docs/PROJECT_SPEC.md)
- [구현 TODO](TODO.md)
# mini-siem
