# MiniSIEM

보안 이벤트를 수집하고, Splunk처럼 검색하며, 임계치 기반 탐지 규칙으로 Alert를 만드는 학습용 로컬 웹 애플리케이션이다.

> [!WARNING]
> **로컬에서만 쓴다.** 로그인은 있지만 TLS가 없어 비밀번호, 세션, 수집 토큰이 암호화되지 않은 채 오간다. 권한 구분도 없어 로그인한 사람은 누구나 모든 이벤트를 읽고 규칙을 바꿀 수 있다.
>
> - 외부나 공용 네트워크에 공개하지 않는다. 모든 포트는 `127.0.0.1`에만 게시한다.
> - 실제 로그, 개인정보, 비밀번호와 키를 넣지 않는다. 합성 데이터만 쓴다.

## 빠른 시작

Docker Engine 28.0.0 이상과 Docker Compose가 필요하다. Go는 필요 없다. 호스트의 8080, 8123, 9000, 5432 포트가 비어 있어야 한다. 전에 이 저장소의 Compose를 실행한 적이 있으면 [이전 구성에서 옮기기](#이전-구성에서-옮기기)를 먼저 본다. 저장소를 받는다.

```sh
git clone https://github.com/J0JIN/mini-siem.git
cd mini-siem
```

DB, API, worker를 띄운다. 처음에는 이미지를 받고 빌드하느라 몇 분 걸린다.

```sh
docker compose up -d --build --wait
```

기본 계정과 기본 비밀번호는 없다. 로그인할 계정 `analyst`와, 이벤트를 넣을 때 쓰는 수집 토큰 `demo`를 만든다. 아래 첫 명령만 먼저 실행하고, 비밀번호를 15자 이상 입력한 뒤 Enter를 누른다. 입력하는 글자는 보이지 않는다.

```sh
IFS= read -rs PW
```

```sh
printf '%s' "$PW" | docker compose exec -T api admin user create analyst
export MINISIEM_INGEST_TOKEN=$(docker compose exec -T api admin token create demo)
```

PowerShell에서는 이렇게 한다. 비밀번호는 영문자, 숫자, 기호로만 정한다. Windows PowerShell 5.1은 한글을 `?`로 바꿔 넘긴다.

```powershell
[Net.NetworkCredential]::new('', (Read-Host -AsSecureString '비밀번호')).Password | docker compose exec -T api admin user create analyst
$env:MINISIEM_INGEST_TOKEN = docker compose exec -T api admin token create demo
```

같은 셸에서 합성 이벤트 1,000건을 넣는다.

```sh
docker compose exec -T -e MINISIEM_INGEST_TOKEN api generator
```

`accepted`가 1000이면 모두 저장된 것이다. 대부분 정상 이벤트이고, 마지막 8건은 같은 IP가 잇달아 낸 로그인 실패다. `generator`가 끝난 뒤 30초 안에 기본 규칙 "반복 로그인 실패"가 Alert를 만든다. 브라우저에서 <http://127.0.0.1:8080/#/alerts>를 열고 `analyst`로 로그인하면 보인다. 비어 있으면 몇 초 뒤 "조회"를 누른다. 전에 만든 Alert가 있으면 [여러 번 실행할 때](#여러-번-실행할-때)를 보고 구별한다. 이어서 Search 화면에서 [검색 문법](docs/SEARCH_SYNTAX.md)의 예시를 검색해 본다.

`curl`로 보려면 먼저 로그인해 쿠키를 파일로 받는다. 비밀번호에 `"`나 `\`가 있으면 앞에 `\`를 붙여야 한다.

```sh
printf '{"username":"analyst","password":"%s"}' "$PW" |
  curl -fsS -c .minisiem-cookie -H 'Content-Type: application/json' -d @- http://127.0.0.1:8080/api/v1/login
```

```sh
curl -b .minisiem-cookie 'http://127.0.0.1:8080/api/v1/alerts?status=open'
```

```text
{"items":[{"id":"...","rule_name":"반복 로그인 실패","severity":4,"status":"open","group_key":"src_ip=...","event_count":8,...}],"next_cursor":null}
```

이 문서의 다른 `curl` 예시도 이 쿠키를 쓴다. sh 문법이므로 Windows에서는 Git Bash에서 실행한다. PowerShell에서 시작했으면 그 셸에서 비밀번호(`IFS= read -rs PW`)와 `MINISIEM_INGEST_TOKEN`을 다시 지정한다. 쿠키 파일을 가진 사람은 그 사용자로 접속할 수 있다. 다 쓰면 로그아웃하고 지운다([계정과 수집 토큰](#계정과-수집-토큰)).

### 여러 번 실행할 때

`generator`는 수집 API로 이벤트를 더하기만 한다. 기존 데이터를 지우지 않는다. 새 셸에서는 `MINISIEM_INGEST_TOKEN`을 다시 지정한다. 토큰을 옮겨 두지 않았으면 `admin token create`에 다른 이름을 주어 새로 만든다.

- 실행할 때마다 새 이벤트 1,000건이 저장된다. 이전 실행의 이벤트와 중복으로 처리되지 않는다.
- Alert가 생긴 지 10분(`cooldown_seconds`) 안에 다시 실행하면 새 Alert가 생기지 않고, 있던 Alert의 `event_count`, `updated_at`과 근거가 바뀐다. 그 Alert가 `closed`면 바뀌지도 않는다.
- 새 Alert를 바로 보려면 `docker compose exec -T -e MINISIEM_INGEST_TOKEN api generator -seed 2`처럼 `-seed`를 바꾼다. 공격자의 IP가 달라져 다른 Alert가 된다. 목록은 최근에 만든 것부터 나오므로, 맨 위의 `created_at`이 `generator` 출력의 `end`보다 늦으면 이번에 생긴 것이다. 둘 다 UTC다.

다른 옵션은 [샘플 이벤트 만들기](#샘플-이벤트-만들기)에 있다.

### 종료와 초기화

```sh
docker compose down       # 종료. 데이터는 남는다
docker compose down -v    # 종료하고 이벤트, 규칙, Alert, 계정, 토큰, 감사 로그를 모두 지운다. 되돌릴 수 없다
```

기본 규칙은 다음에 띄울 때 다시 들어간다. 계정과 토큰은 새로 만든다. 다른 폴더에 받은 저장소도 같은 볼륨을 쓰므로 함께 지워진다([실행 설정](#실행-설정)).

## 문제 해결

### Alert가 보이지 않을 때

이벤트를 넣고 30초가 지나도 Alert가 없으면 차례로 확인한다.

1. `generator`의 `accepted`가 1000인가. 아니면 출력의 "멈춘 이유"를 본다.
2. 앞서 넣은 이벤트로 만든 Alert가 있는가. [10분 안에는 새로 생기지 않는다](#여러-번-실행할-때). `status` 조건 없이 `curl -b .minisiem-cookie http://127.0.0.1:8080/api/v1/alerts`로 `closed`까지 본다.
3. worker가 실행 중인가. `docker compose ps -a worker`가 `Up`이어야 한다. 아니면 `docker compose logs worker`를 본다.
4. "반복 로그인 실패" 규칙이 켜져 있고 성공했는가. `curl -b .minisiem-cookie http://127.0.0.1:8080/api/v1/rules`에서 이 규칙의 `enabled`와 `last_run.success`가 `true`여야 한다. 이름에 "(예제)"가 있는 규칙은 처음부터 꺼져 있다.
5. 규칙은 최근 5분의 이벤트만 본다. worker가 5분 넘게 멈춰 있었거나 `-end`로 지난 시각을 지정했으면 다시 넣는다. 호스트에서 `go run ./cmd/generator`로 보냈으면 호스트와 컨테이너의 시각이 같은지도 본다.

데모 이벤트는 기본 규칙 중 "반복 로그인 실패"에만 걸린다. 심각도 5인 이벤트가 없고, 악성코드 차단은 여러 호스트에 흩어져 있다.

### 503이 계속될 때

`docker compose logs api`에서 `health check failed`나 `auth store failed`의 `cause`를 본다. 뒤의 것(`code`는 `auth_store_failed`)은 PostgreSQL에서 로그인이나 토큰을 확인하지 못한 것이다.

| `cause` | 의미 |
|---|---|
| `sqlstate:28P01` | PostgreSQL 비밀번호 불일치. 볼륨을 만들 때의 비밀번호로 되돌리거나 `docker compose exec postgres psql -U minisiem -c '\password'`로 바꾼다 |
| `clickhouse:516` | ClickHouse 계정 또는 비밀번호 불일치. `up`을 다시 실행해 같은 값으로 컨테이너를 만든다 |
| `connect`, `timeout` | DB가 꺼져 있거나 응답하지 않음, 또는 DSN의 주소나 포트가 틀림. `docker compose ps -a`와 DSN을 확인한다. ClickHouse 연결 풀의 자리가 모두 사용 중일 때도 `timeout`이다 |

`migrate`가 실패하면 API와 worker가 시작하지 않는다. `docker compose logs migrate`에서 어느 DB의 어느 단계인지 본다. PostgreSQL 오류의 분류는 위 표와 같다.

### 이전 구성에서 옮기기

포트를 `127.0.0.1`로 제한하기 전의 Compose를 실행한 적이 있으면 먼저 옮긴다. 옛 컨테이너가 남아 있으면 외부에 열린 포트도 그대로 남는다. 포트 제한과 계정 변경은 컨테이너를 다시 만들어야 적용된다. 프로젝트 이름이 폴더 이름에서 `minisiem`으로 바뀌었으므로 이전 이름을 먼저 확인한다.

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

### 인증이 없던 버전에서 올릴 때

새 이미지로 `docker compose up -d --build --wait`를 실행하면 계정과 토큰의 테이블이 생긴다. 이벤트, 규칙, Alert는 그대로다. 그 뒤에는 로그인과 토큰 없이는 아무것도 되지 않으므로 이어서 할 일이 있다.

1. [계정과 수집 토큰](#계정과-수집-토큰)을 만든다. 만들기 전에는 화면에 들어갈 수 없다.
2. collector와 generator를 새 버전으로 바꾸고 `MINISIEM_INGEST_TOKEN`을 지정한다. 옛 collector는 토큰을 보내지 못해 401을 받으면 위치를 남기고 끝난다. 새 collector를 같은 상태 파일로 실행하면 그 자리에서 이어서 보낸다.
3. 직접 만든 수집 프로그램에는 `Authorization: Bearer <토큰>`을, 다른 API를 쓰는 스크립트에는 로그인을 더한다.
4. 열어 둔 화면은 새로 고친다.

인증이 없던 버전의 API로 되돌리면 새 스키마에서도 동작하지만 **인증이 없는 상태로 돌아간다.** 새 버전의 collector와 generator를 계속 쓰면 그때도 `MINISIEM_INGEST_TOKEN`이 지정돼 있어야 시작한다. [감사 로그](#감사-로그)가 없던 버전으로 되돌린 동안의 로그인과 변경은 기록되지 않는다.

## 계정과 수집 토큰

사람은 계정으로 로그인하고, 이벤트를 보내는 프로그램은 수집 토큰을 쓴다. 둘 다 서버에서 `admin` 명령으로만 만들고 끈다.

| 명령 (`docker compose exec -T api` 뒤에 붙인다) | 기능 |
|---|---|
| `admin user create <아이디>` | 계정 만들기. 비밀번호는 표준 입력으로 받는다 |
| `admin user password <아이디>` | 비밀번호 바꾸기. 끈 계정이면 다시 켠다. 그 계정의 세션이 모두 끝난다 |
| `admin user disable <아이디>` | 계정 끄기. 그 계정의 세션이 모두 끝난다 |
| `admin token create <이름>` | 수집 토큰 만들기. 토큰은 이때 한 번만 보인다 |
| `admin token disable <이름>` | 수집 토큰 끄기. 다시 켤 수 없다 |
| `admin audit` | [감사 로그](#감사-로그) 보기 |

비밀번호를 인자로 넘기면 셸 기록에 남는다. 먼저 입력받고(다음 명령과 함께 붙여 넣지 않는다) 파이프로 넘긴다.

```sh
IFS= read -rs PW
```

```sh
printf '%s' "$PW" | docker compose exec -T api admin user password analyst
```

- 아이디와 이름은 영문 소문자나 숫자로 시작하는 64자까지이고 `.`, `_`, `-`도 쓸 수 있다. 끈 것의 이름은 다시 쓸 수 없다. 비밀번호는 15자 이상, 1,024바이트까지다.
- Compose를 쓰지 않으면 [API와 같은 환경 변수](#api-직접-실행)로 `go run ./cmd/admin user create analyst`를 실행한다.
- 토큰은 보내는 프로그램마다 따로 만든다. 새 나간 것만 끌 수 있다.
- DB에는 비밀번호를 사용자마다 다른 salt로 PBKDF2-HMAC-SHA256 60만 번 계산한 값과, 세션과 토큰의 SHA-256만 저장한다.

**로그인이 필요한 곳.** `/api/v1`의 모든 경로다. 없는 경로도 로그인하지 않으면 401이다. 예외는 다음뿐이다.

| 경로 | 조건 |
|---|---|
| `POST /api/v1/login`, `GET /api/v1/health`, `GET /metrics` | 없음. 상태와 지표에는 이벤트의 내용이 없고 건수는 있다 |
| `POST /api/v1/events`, `POST /api/v1/events/bulk` | `Authorization: Bearer <수집 토큰>`. 로그인으로는 보낼 수 없다 |
| 화면의 HTML, CSS, JavaScript | 없음 |

수집 토큰으로는 다른 API를 쓸 수 없다.

| 상태 | `code` | 뜻 |
|---|---|---|
| 401 | `unauthenticated` | 로그인하지 않았거나 세션이 끝났다 |
| 401 | `invalid_credentials` | 아이디나 비밀번호가 틀렸다. 없는 계정과 끈 계정도 같다 |
| 401 | `invalid_token` | 수집 토큰이 없거나 틀렸거나 꺼졌다 |
| 403 | `cross_origin` | 다른 사이트의 페이지가 보낸 바꾸는 요청이다 |
| 429 | `too_many_attempts` | 같은 주소에서 같은 아이디로 1분에 5번 틀렸다. 확인 중인 시도도 세므로 여섯 번 이상 동시에 로그인하면 비밀번호가 맞아도 나올 수 있다. `Retry-After` 뒤에 다시 한다 |
| 429 | `too_many_requests` | 로그인이 몰렸다. 비밀번호는 동시에 2개까지 확인한다 |
| 503 | `auth_store_failed` | PostgreSQL이 2초 안에 답하지 않아 확인하지 못했거나 로그인을 기록하지 못했다. 인증을 건너뛰지 않는다 |

**세션**

- 로그인한 때부터 12시간이 지나면 끝난다. 쓰고 있어도 늘어나지 않는다. 화면은 보던 자리에서 다시 로그인을 받고, 쓰던 메모를 그대로 둔다.
- 로그아웃하면 서버에서도 끝나고 같은 브라우저의 다른 탭도 로그인 화면이 된다. 저장하지 않은 메모와 규칙은 사라진다. 다른 사용자가 로그인해도 앞 사용자의 화면은 모두 비운다. 브라우저의 방문 기록에 남은 주소(검색식)는 지우지 못한다.
- `curl`로 받은 세션은 이렇게 끝낸다.

```sh
curl -b .minisiem-cookie -X POST http://127.0.0.1:8080/api/v1/logout && rm .minisiem-cookie
```

**한계**

- 쿠키에 `Secure`가 없다. API가 http로만 받기 때문이다. 쿠키는 포트를 가리지 않으므로 `127.0.0.1`의 다른 포트에서 실행한 웹 서버에도 이 쿠키가 전송된다. 믿을 수 없는 프로그램을 같은 PC에서 띄워 두고 접속하지 않는다.
- 로그인 실패는 보낸 주소와 아이디마다 API의 메모리에서 센다. Compose에서는 이 PC의 모든 접속이 같은 주소로 보이므로, 누가 계속 틀리면 그동안 그 아이디로 새로 로그인하지 못할 수 있다. 이미 로그인한 세션은 그대로이고, API를 다시 시작하면 바로 풀린다.
- 토큰을 요청마다 PostgreSQL에서 확인하므로 끈 토큰은 바로 막힌다. 대신 PostgreSQL이 멈추면 수집도 503이다. generator와 collector는 다시 보낸다.
- 계정과 토큰의 목록을 보는 명령은 없다.

### 감사 로그

로그인과 로그아웃, 규칙과 Alert의 변경, 계정과 토큰의 변경을 누가 했는지 PostgreSQL에 남긴다. 변경과 기록은 한 트랜잭션이라 기록하지 못하면 변경도 되지 않는다. 화면과 HTTP API는 없고 서버에서 본다.

```sh
docker compose exec -T api admin audit                        # 최근 100건
docker compose exec -T api admin audit -user kim -from 2026-12-26T00:00:00+09:00 -to 2026-12-27T00:00:00+09:00 -limit 1000
# 2026-12-26T01:02:03.123456Z kim rule.update <규칙 id> {"name": "반복 로그인 실패", "changes": {"threshold": [5, 10]}}
```

한 줄에 한 건이고 시각(UTC), 한 사람, 한 일, 대상, 내용의 순서다. 최근 것부터 나온다. `-from`은 포함하고 `-to`는 포함하지 않는다. `-limit`는 1,000까지다. 줄바꿈과 터미널 제어 문자는 `\u000a`처럼 바꿔 보인다.

| 한 일 | 적는 내용 |
|---|---|
| `login`, `logout` | 없음. 시간이 지나거나, 같은 브라우저에서 다시 로그인하거나, 비밀번호를 바꾸거나 계정을 꺼서 끝난 세션은 따로 적지 않는다 |
| `login.failed` | 한 사람은 시도한 아이디다. 없는 아이디는 비밀번호를 잘못 넣은 것일 수 있어 `-`로만 적는다 |
| `rule.create`, `rule.delete` | 규칙의 모든 필드. `single_alert`는 켰을 때만 |
| `rule.update` | 고치기 전의 이름과, 바뀐 필드마다 `[전, 뒤]` |
| `rule.run` | 직접 실행한 규칙의 이름. 실행을 시작한 때 적으며 성공했는지는 적지 않는다 |
| `alert.status`, `alert.assignee`, `alert.note` | 규칙의 id와 이름, 그룹, `[전, 뒤]`. 메모는 내용 대신 번호(`alert_notes`의 `id`)를 적는다. 그룹을 모은 Alert의 상태나 담당자면 그때의 `group_count`도 적는다. 새 그룹을 확인한 것은 `"status": ["investigating", "investigating"]`이다 |
| `user.create`, `user.password`, `user.disable`, `token.create`, `token.disable` | 한 사람은 `_admin`이다. 끈 계정을 다시 켰으면 `"enabled": [false, true]` |

- 거부된 요청과 바뀐 것이 없는 요청(같은 내용으로 다시 저장, 이미 끈 계정 끄기)은 적지 않는다. worker가 만들거나 갱신한 Alert도 적지 않는다.
- `_admin`은 서버에서 `admin` 명령을 실행할 수 있는 모든 사람이다. 누구였는지는 구분하지 못한다.
- 로그인 실패는 계정마다, 그리고 없는 아이디를 모두 합쳐 한 시간에 30건까지 적는다. 마지막 건에 `"limit_reached": true`가 있으면 그 뒤에 적지 않은 실패가 있을 수 있다. 계정이 10개일 때 누가 쉬지 않고 시도해도 하루 7,920건이다. 여러 번 틀려 막힌 시도(429)는 비밀번호를 확인하지 않으므로 적지 않는다. 이런 요청도 API의 요청 로그에는 남는다.
- 막힌 시도와 상한 뒤의 실패는 누구를 노렸는지 알 수 없다. API의 요청 로그에는 아이디와 보낸 주소가 없다. 감사 로그에도 보낸 주소는 없다.
- PostgreSQL이 비정상 종료하면 직전 약 1초의 로그인 실패 기록이 사라질 수 있다.
- 기록은 스스로 지워지지 않는다. 고치거나 지우는 명령과 API도 없다. 다만 PostgreSQL의 관리자는 고칠 수 있고 그것을 알아낼 방법은 없다. `docker compose down -v`는 감사 로그도 지운다.
- 검색, 조회, 미리보기, 저장된 검색의 변경은 적지 않는다. 이 기능이 없던 때의 변경도 없다.

## 실행 설정

```sh
curl http://127.0.0.1:8080/api/v1/health
```

- `health`는 두 DB가 준비되면 200, 하나라도 준비되지 않으면 API가 응답하면서 503과 `components`별 상태를 준다. `summary`는 최근 실패의 요약이며 상태 코드에 영향을 주지 않는다([운영 지표](#운영-지표)).
- DB 비밀번호의 로컬 기본값은 `minisiem`이다. `CLICKHOUSE_PASSWORD`, `POSTGRES_PASSWORD` 환경 변수나 `.env`로 바꾼다. DSN에 그대로 들어가므로 영문자와 숫자만 쓴다.
- PostgreSQL 비밀번호는 볼륨을 처음 만들 때만 적용된다. 이후에는 DB에서 직접 바꾸거나 볼륨을 새로 만든다.
- Docker Engine 28.0.0 이상을 쓴다. [이전 버전에서는](https://docs.docker.com/engine/network/port-publishing/) 같은 L2 네트워크의 다른 장비가 `127.0.0.1`에 게시한 포트에 접근할 수 있다.
- 모든 worktree와 clone이 `minisiem` 프로젝트의 컨테이너와 볼륨을 함께 쓴다. 한쪽에서 `down -v`를 실행하면 공용 데이터가 지워진다. 분리하려면 모든 명령에 `-p <작업 이름>`을 붙인다. 호스트 포트가 같아 동시에 띄울 수는 없다.

### API 직접 실행

`go run`은 `.env`를 읽지 않으므로 환경 변수를 직접 지정한다. 아래는 Compose DB에 기본 비밀번호로 접속하는 예다. PowerShell에서는 `$env:이름 = "값"`으로 지정한다.

```sh
docker compose stop api    # 8080 포트를 비운다
export CLICKHOUSE_DSN='clickhouse://minisiem:minisiem@127.0.0.1:9000/minisiem'
export POSTGRES_DSN='postgres://minisiem:minisiem@127.0.0.1:5432/minisiem?sslmode=disable'
go run ./cmd/api
```

기본 주소는 `127.0.0.1:8080`이고 `HTTP_ADDR`로 바꾼다.

같은 환경 변수로 `go run ./cmd/migrate`를 실행하면 두 DB의 스키마를 만들고, `go test ./...`를 실행하면 DB 테스트까지 돈다. 테스트는 `minisiem_test_`로 시작하는 임시 database를 만들고 지우므로 database를 만들 권한이 필요하다. 변수가 없으면 그 DB의 테스트를 건너뛴다.

### 브라우저 테스트

Node.js 20 이상과 Chrome이 필요하다. 의존성은 `webtest` 폴더에만 설치하며 API 바이너리와 이미지에는 들어가지 않는다.

```sh
cd webtest
npm ci
npx playwright test qunit    # 화면 코드의 QUnit 테스트. 서버가 필요 없다
export MINISIEM_USER=analyst MINISIEM_PASSWORD="$PW"
npx playwright test          # Compose가 떠 있을 때. 실제 화면까지 확인한다
```

전체 테스트에는 [계정과 수집 토큰](#계정과-수집-토큰)이 필요하다. 토큰은 `MINISIEM_INGEST_TOKEN`으로 넘긴다.

전체 테스트는 실행할 때마다 합성 이벤트 약 270건과 Alert 약 70건을 그 API의 DB에 넣고 지우지 않는다. 이벤트의 `source`는 `e2e-`로, Alert의 규칙 이름은 `e2e `로 시작한다. 만든 규칙과 저장된 검색은 지운다. 규칙이 Alert를 만드는 것까지 확인하므로 worker도 떠 있어야 한다. 건수를 비교하므로 테스트하는 동안 다른 곳에서 이벤트를 넣지 않는다. 다른 주소의 API는 `MINISIEM_URL`로 지정한다.

## 이벤트 수집

| 경로 | `Content-Type` | 한도 |
|---|---|---|
| `POST /api/v1/events` | `application/json` | 이벤트 1건, 본문 256KiB |
| `POST /api/v1/events/bulk` | `application/json`(배열) 또는 `application/x-ndjson` | 10,000건, 본문 16MiB, 이벤트마다 256KiB |

보내려면 [수집 토큰](#계정과-수집-토큰)이 필요하다. 아래는 `MINISIEM_INGEST_TOKEN`에 넣어 둔 토큰을 쓴다. `-H @-`로 넘기면 토큰이 프로세스 목록에 남지 않는다.

```sh
token() { printf 'Authorization: Bearer %s' "$MINISIEM_INGEST_TOKEN"; }
now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
event='{"timestamp":"'$now'","source_type":"auth","source":"sshd","severity":3,"category":"authentication","action":"failure","message":"failed password","src_ip":"10.0.0.8"}'

token | curl -H @- -H 'Content-Type: application/json' -H "Idempotency-Key: example-$now-1" \
  -d "$event" http://127.0.0.1:8080/api/v1/events
# {"id":"...","duplicate":false}

token | curl -H @- -H 'Content-Type: application/x-ndjson' -H "Idempotency-Key: example-$now-2" \
  --data-binary "$(printf '%s\n' "$event" '{}')" http://127.0.0.1:8080/api/v1/events/bulk
# {"accepted":1,"rejected":1,"duplicates":0,"errors":[{"index":1,"errors":[...]}]}
```

`timestamp`, `source_type`, `source`, `severity`(1~5), `message`는 필수다. 200은 저장이 확인됐다는 뜻이다. `accepted`와 `rejected`의 합은 보낸 이벤트 수이고, `duplicates`는 `accepted` 중 이미 저장돼 있던 수다. `errors`는 앞쪽 100건까지만 담으며, `index`는 0부터 세고 NDJSON의 빈 줄은 건너뛴다. bulk의 형식은 `Content-Type`이 아니라 본문의 첫 글자로 정한다. `[`면 배열, 아니면 NDJSON이다.

### 재시도

`Idempotency-Key`(1~255바이트)를 붙이면 응답을 받지 못했을 때 **같은 키로 같은 본문을** 다시 보내 저장되지 않은 이벤트만 저장할 수 있다. 요청마다 새 키를 쓴다.

- `id`가 없는 이벤트는 키, 요청 안의 순번, 이벤트 원문으로 `id`를 만든다. 순번이나 공백만 달라져도 새 이벤트가 된다.
- 이벤트에 UUID `id`를 직접 넣어도 된다. `id`, `source_type`, `timestamp`가 모두 같은 이벤트가 이미 있거나 요청 안에서 반복되면 처음 것만 저장한다. 나머지 필드가 달라도 덮어쓰지 않는다.
- 키도 `id`도 없으면 중복을 확인하지 않으므로 다시 보낸 만큼 저장된다.

정확히 한 번 저장된다는 보장은 없다. 같은 요청을 동시에 보내거나, 제한 시간이 지난 저장이 뒤늦게 끝나면 중복될 수 있다. 응답을 기다리다 끊으면 API는 기다리기를 멈추지만 DB는 저장을 마칠 수 있다. 바로 재시도하지 말고 몇 초 뒤에 한다. 드물게 원본만 저장되고 분 단위 집계가 빠진 경우에는 재시도가 그 이벤트를 건너뛰므로 집계가 복구되지 않는다.

| 상태 | `code` | 다시 보내기 |
|---|---|---|
| 400 | `invalid_event`, `all_events_rejected`, `empty_request`, `malformed_request`, `invalid_idempotency_key` | 요청을 고친다 |
| 401 | `invalid_token` | 토큰을 고친 뒤 보낸다. 본문은 읽지 않았고 저장된 이벤트는 없다 |
| 400, 408 | `incomplete_body`, `body_timeout` | 본문은 5초 안에 모두 보내야 한다 |
| 413 | `body_too_large`, `too_many_events` | 나눠 보낸다 |
| 405 | `method_not_allowed` | `POST`로 보낸다 |
| 415 | `unsupported_media_type` | `Content-Type`을 고친다 |
| 422 | `storage_rejected` | 소용없다. DB가 값을 거부했다 |
| 429 | `too_many_requests` | `Retry-After` 뒤에 보낸다. 저장된 이벤트는 없다 |
| 503 | `auth_store_failed` | `Retry-After` 뒤에 보낸다. 토큰을 확인하지 못했고 저장된 이벤트는 없다 |
| 503 | `storage_timeout` | `Retry-After` 뒤에 같은 키와 같은 본문으로 보낸다 |
| 503 | `storage_failed` | 일시적인 장애인지 이벤트가 원인인지 알 수 없다. 같은 키와 같은 본문으로 몇 번만 다시 보낸다 |

503이 계속되면 나눠 보내야 할 수 있다. 나누면 순번이 바뀌어 `Idempotency-Key`만으로는 이미 저장된 이벤트를 알아보지 못하고 중복 저장한다. 나눠 보낼 가능성이 있으면 처음부터 이벤트마다 `id`를 넣는다.

- 저장 실패(422, 503)의 `details`에는 저장이 확인된 건수 `stored`와 `duplicates`, `rejected`, `retry`(`yes`, `no`, `unknown`)가 있다. 503에서는 `stored`보다 많이 저장됐을 수 있다.
- 저장은 한 번에 4개 요청까지 처리한다. 동시에 받는 요청은 저장 중인 요청을 포함해 `/events` 32개, `/events/bulk` 8개까지이며 넘으면 429다. 응답은 요청을 받은 뒤 10초 안에 온다.
- 원인은 API 로그의 `event store failed`에서 `cause`로 확인한다. `clickhouse:241`은 메모리 부족이다. 이벤트가 커서 매번 실패하는 경우와 서버가 잠시 바쁜 경우를 구분할 수 없다. `pool_timeout`은 ClickHouse 연결 풀의 자리가 모두 사용 중이라는 뜻이다.

### 샘플 이벤트 만들기

`cmd/generator`는 합성 auth, network, endpoint 이벤트를 bulk API로 보낸다. 옵션이 없으면 최근 1시간에 걸친 1,000건을 로컬 API로 보낸다. Compose로 띄웠으면 Go 없이 `docker compose exec -T -e MINISIEM_INGEST_TOKEN api generator`에 같은 옵션을 붙인다. [수집 토큰](#계정과-수집-토큰)은 `MINISIEM_INGEST_TOKEN` 환경 변수로만 받고 인자로는 받지 않는다.

```sh
go run ./cmd/generator
go run ./cmd/generator -count 100000 -batch 10000 -range 24h -rate 5000
```

| 옵션 | 기본값 | 설명 |
|---|---|---|
| `-url` | `http://127.0.0.1:8080` | API 주소 |
| `-count` | 1000 | 보낼 이벤트 수 |
| `-batch` | 5000 | 요청 하나의 이벤트 수(최대 10,000) |
| `-concurrency` | 4 | 동시 요청 수(최대 4). API가 동시에 저장하는 수와 같다 |
| `-rate` | 0 | 초당 이벤트 수. 0이면 제한하지 않는다 |
| `-seed` | 1 | 난수의 시작값 |
| `-end`, `-range` | 현재, `1h` | 이벤트 시각은 `end`에서 끝나는 `range` 동안 고르게 퍼진다. 시작은 30일 전보다 최근이어야 한다. 오래된 이벤트는 TTL로 지워지므로 29일(`696h`) 이하를 권한다 |

- 200건마다 8건은 같은 외부 IP가 70초 동안 이어서 낸 로그인 실패다. 마지막 묶음은 `end`에 끝난다. `category=authentication`, `action=failure`이고 메시지에 `failed password`가 있다.
- 많은 양을 짧은 `range`에 넣으면 정상 이벤트도 탐지 규칙에 걸린다. 대량 적재는 `range`를 `24h` 이상으로 잡는다.
- `seed`, `count`, `end`, `range`가 같으면 같은 이벤트를 만든다. 실제로 쓴 값은 실행할 때 출력한다. 요청 키는 실행마다 달라서 다시 실행하면 새 이벤트로 저장된다.
- 408, 429, 503과 연결 오류는 같은 키와 본문으로 8번까지 다시 보낸다. 그래도 실패하거나 다시 보내도 소용없는 오류면 새 요청을 멈춘다. 401과 403이면 한 번 알리고 토큰이 쓸 수 있게 될 때까지 같은 요청을 되풀이한다. 토큰을 바꾸려면 Ctrl+C로 끝내고 다시 실행한다.
- Ctrl+C를 누르면 보낸 요청의 응답만 기다린 뒤 결과를 출력한다. 한 번 더 누르면 바로 끝난다.
- 종료 코드는 `count`건이 모두 저장된 것을 확인했을 때만 0이다. 옵션이 잘못되면 2, 나머지는 1이다. `go run`은 0이 아니면 항상 1로 끝난다.

### 로그 파일 수집

`cmd/collector`는 로그 파일 하나에 붙는 줄을 1초마다 읽어 bulk API로 보낸다. Ctrl+C를 누를 때까지 계속 돈다. Compose에는 들어 있지 않아 Go로 실행한다. [수집 토큰](#계정과-수집-토큰)은 `MINISIEM_INGEST_TOKEN` 환경 변수로만 받는다.

> [!WARNING]
> 줄 전체가 그대로 저장되고 로그인한 모든 사용자가 검색할 수 있다. 개인정보, 비밀번호, 토큰이 든 로그에는 쓰지 않는다. collector는 가리지 않는다.

```sh
go run ./cmd/collector -file app.log -state app.state.json -source-type application -source my-app
```

| 옵션 | 기본값 | 설명 |
|---|---|---|
| `-file` | 필수 | 읽을 파일. 아직 없으면 생길 때까지 기다린다 |
| `-state` | 필수 | 읽은 위치를 남길 파일. 지우면 처음부터 다시 읽어 중복 저장된다. 옆에 `.lock`, `.tmp` 파일도 만든다 |
| `-from-end` | 꺼짐 | 상태 파일이 없을 때 이미 있는 내용을 건너뛴다. 기본은 처음부터 읽는다 |
| `-format` | `text` | 줄의 형식. `linux-auth`와 `windows-security`는 [인증 로그](#인증-로그), `ecs`는 [ECS 이벤트](#ecs-이벤트)를 해석한다 |
| `-url` | `http://127.0.0.1:8080` | API 주소. 계정이나 쿼리는 넣을 수 없다 |
| `-source-type`, `-source`, `-host`, `-severity` | `application`, 파일 이름, 없음, 1 | 일반 텍스트 줄에만 넣는 값. `-source`는 해석한 인증 이벤트와 ECS 이벤트에도, `-source-type`은 인증이 아닌 ECS 이벤트에도 넣는다 |

- `text`에서 JSON 객체인 줄은 그대로 보내므로 [수집 API의 형식](#이벤트-수집)이어야 한다. 나머지는 일반 텍스트로 보고 줄을 `message`에, **읽은 시각**을 `timestamp`에 넣는다. 오래된 로그를 처음부터 읽으면 모두 지금 일어난 일이 되어 탐지 규칙에 걸릴 수 있다. 같은 묶음의 줄은 시각이 같아 검색에서 순서가 섞인다.
- 빈 줄은 건너뛰고, 줄바꿈이 없는 마지막 줄은 줄바꿈이 올 때까지 기다린다. 256KiB를 넘는 줄과 API가 거부한 줄은 위치와 이유를 로그에 남기고 넘어간다. 로그에 줄의 내용은 남기지 않는다.
- 텍스트 줄은 JSON으로 감싼 크기가 256KiB를 넘거나, 이 PC의 시계가 API보다 24시간 넘게 빠르면 거부된다. UTF-8이 아닌 글자는 텍스트 줄에서는 `U+FFFD`로 바꾸고, JSON 줄은 그대로 보내 거부된다. UTF-16 파일은 읽지 못한다.
- 저장이 확인된 위치만 상태 파일에 남긴다. 보내다 꺼져도 다음에 같은 이벤트로 다시 보내므로 중복 저장되지 않는다. [재시도](#재시도)의 드문 예외는 같다. Windows에서는 정전으로 상태 파일이 이전 내용으로 돌아가면 중복될 수 있다. 상태 파일이 손상됐거나 다른 collector가 쓰고 있으면 시작하지 않는다.
- 401과 403이면 위치를 넘기지 않고 `check the ingest token` 경고를 남기며 기다린다. 토큰을 고쳐 다시 실행하면 그 줄부터 이어서 보내고 빠지거나 중복되지 않는다.
- 연결 오류, 408, 429, 5xx는 끝없이 다시 보낸다. 다시 보내도 소용없는 응답(404, 422 등)이면 위치를 남기고 종료 코드 1로 끝난다. 원인을 고치고 다시 실행하면 이어서 보낸다. 고칠 수 없으면 collector를 끝낸 뒤 상태 파일의 `offset`을 `end` 값으로 바꿔 그 묶음(최대 10,000줄)을 건너뛴다. 같은 묶음에서 5xx가 끝없이 이어질 때도 같다.

파일이 바뀌면(이름을 바꾸고 새 파일을 만들거나, 복사한 뒤 자르는 `copytruncate`) 이전 파일의 남은 줄을 읽고 새 파일을 처음부터 읽는다. 꺼져 있던 동안 바뀌었으면 같은 폴더에서 이전 파일을 이름과 내용으로 찾는다. `app.log`이면 `app.log`로 시작하는 이름(`app.log.1`, `app.log.old`)과 `app` 뒤에 `.`, `-`, `_`와 숫자가 오는 이름(`app-20261225.log`), 확장자가 없는 `syslog`면 `syslog.1`, `syslog-20261225` 같은 이름이 대상이다. 읽지 못한 줄이 있을 수 있으면 `may be lost` 경고를 남긴다. `was not read` 경고에 나온 파일은 자동으로 읽지 않으므로 직접 확인한다.

- **경고가 나오는 경우:** 이전 파일을 찾지 못했거나 1분쯤 다시 시도해도 읽지 못했다. 내용이 맞는 파일이 여럿이라 그중 하나만 골라 읽었다. 꺼져 있거나 밀린 동안 두 번 이상 바뀌어 가운데 파일을 읽지 않았다. 확인한 줄이 하나도 없는 상태로 꺼진 동안 바뀌었다. 새 파일이 잠겨 30초쯤 다시 여는 사이에 이전 파일이 지워져(압축 등) 나머지를 읽지 못했다.
- **같은 머리말로 시작하는 로그:** 머리말까지만 읽은 상태로 꺼져 있거나 API 응답과 상태 저장을 기다리는 동안 바뀌면, 새 파일을 읽던 파일로 보고 머리말 뒤부터 읽는다. 이전 파일의 나머지와 새 파일의 머리말은 읽지 않고 경고만 한다.
- **빠지지 않았는데 나올 수 있는 경우:** 읽는 중이거나 이미 다 읽은 파일을 `app.log.1`, `app.log.bak` 같은 이름으로 복사해 두었다. 이름이 위의 규칙에 맞는 다른 로그(`app-2.log`)가 있다. 압축한 뒤 원본의 수정 시각을 압축본에 남기지 않는 도구를 쓴다(logrotate와 gzip은 남긴다).
- **경고 없이 빠질 수 있는 경우:** 가운데 파일의 수정 시각이 앞 파일과 거의 같거나 더 이르다. 가운데 파일이 지워졌거나, 다른 폴더로 옮겨졌거나, 이름이 위의 규칙과 다르다. 머리말까지만 읽은 뒤 요청을 재시도하지 않고 3초 안에 같은 머리말로 시작하는 파일로 바뀐다(재시도가 있었으면 확인한다). 새 파일에 내용이 생긴 뒤 다른 프로세스가 이전 파일에 더 쓴다. `copytruncate`가 복사하고 자르는 사이에 쓴다. 잘린 파일이 전과 같은 내용으로 다시 커진다. 파일 서버의 시계가 이 PC와 다르다.
- **중복될 수 있는 경우:** 파일이 있는데 열 수 없으면(백신이나 백업이 잠갔을 때) 30초쯤 다시 연 뒤 옆에서 이전 파일을 찾는다. 그보다 오래 잠겨 있고 옆에 복사본이 있으면 복사본을 이전 파일로 읽고, 잠금이 풀린 파일을 처음부터 다시 보낸다. 이때 `may be stored twice` 경고를 남긴다. 파일이 잠시 없어졌다가(다른 이름으로 옮겼다가) 돌아오고 옆에 복사본이 있어도 전체가 중복되며, 이때는 경고가 없다.
- 편집기로 저장하면 새 파일로 보아 처음부터 다시 읽을 수 있다.

#### 인증 로그

`-format`을 지정하면 인증 줄을 `source_type=auth`, `category=authentication`인 이벤트로 바꾼다. 줄에 있는 시각, `host`, `username`, `src_ip`, `process_name`을 채우고 원래 줄은 `message`에 남긴다. 성공은 `action=success`(심각도 1), 실패는 `action=failure`(심각도 3)라 기본 규칙 "반복 로그인 실패"가 그대로 센다.

```sh
go run ./cmd/collector -format linux-auth -file /var/log/auth.log -state auth.state.json -source web-1
go run ./cmd/collector -format windows-security -file "$HOME/security.xml" -state security.state.json -source pc-1
```

해석하지 못했거나 아래에서 세지 않는 줄은 버리지 않고 일반 텍스트로 보낸다. 이때 시각은 읽은 시각이다. JSON 줄도 일반 텍스트로 보낸다.

**`linux-auth`**는 rsyslog가 쓰는 `Dec 25 13:00:01 host sshd[1]: ...`와 RFC 3339 시각의 줄을 읽는다. 비밀번호를 한 번 틀리면 여러 줄이 남으므로 한 종류만 센다.

| 프로그램 | 세는 줄 | 세지 않는 줄 |
|---|---|---|
| sshd | `Accepted ...`, `Failed password ...`, `error: PAM: ... for ... from ...`(keyboard-interactive) | `pam_unix(sshd:auth)`, `Failed publickey`, `Failed none`, `Failed keyboard-interactive/pam`, `Invalid user`, `Connection closed by ...` |
| su | `(to root) alice on ...`, `FAILED SU ...`, `+`나 `-`로 시작하는 줄. `username`은 바꿀 대상이다 | `pam_unix(su:auth)`, `Successful su for ...`, `FAILED su for ...` |
| sudo | 실행한 명령(성공), `N incorrect password attempts`(실패 N건) | `pam_unix(sudo:auth)`, `NOT in sudoers`, `a password is required` |
| 그 밖 | `pam_unix(...:auth): authentication failure`(1건), `PAM N more authentication failures`(N건) | 다른 PAM 모듈과 프로그램의 줄 |

- 공개 키 거부는 가진 키를 차례로 내보는 정상 로그인에서도 남아 세지 않는다. 비밀번호를 시도하지 않고 끊은 접속도 세지 않는다.
- `message repeated N times: [ ... ]`는 N건으로 보낸다. 줄 하나는 최대 100건이며, 넘으면 `repeated line counted only up to the limit` 경고를 남긴다.
- 연도가 없는 시각은 읽은 시각에서 가장 가까운 지난 시각으로 본다. 24시간까지는 앞선 시계로 보아 미래도 받는다. 시간대는 collector를 실행한 PC의 것이므로 로그를 쓴 장비와 다르면 RFC 3339 시각을 쓴다. 30일보다 오래된 줄은 거부되고 위치와 이유가 로그에 남는다.

**`windows-security`**는 한 줄에 이벤트 하나인 XML을 읽는다. 4624는 성공, 4625는 실패다. 4634, 4647, 4648, 4740, 4768, 4771, 4776은 `event_code`와 필드만 채우고 `action`은 비워 둔다. 한 번의 실패가 4625와 4776처럼 함께 남기 때문이다. 관리자 PowerShell에 다음을 붙여 넣으면 그때부터 생긴 이벤트를 5초마다 파일에 붙인다.

```powershell
& {
  $ErrorActionPreference = 'Stop'
  $out = "$HOME\security.xml"
  $ids = (4624, 4625, 4634, 4647, 4648, 4740, 4768, 4771, 4776 | ForEach-Object { "EventID=$_" }) -join ' or '
  $last = (Get-WinEvent -LogName Security -MaxEvents 1).RecordId
  while ($true) {
    try {
      Get-WinEvent -LogName Security -FilterXPath "*[System[($ids) and EventRecordID>$last]]" -Oldest |
        ForEach-Object { $last = $_.RecordId; $_.ToXml() -replace '[\r\n]+', ' ' } |
        Out-File -Append $out -Encoding utf8
    } catch {
      if ($_.FullyQualifiedErrorId -notlike 'NoMatchingEventsFound*') { throw }
    }
    Start-Sleep 5
  }
}
```

권한이 없거나 파일이 잠깐 잠긴 것 같은 오류가 나면 보여 주고 끝나므로 다시 붙여 넣는다. 꺼져 있던 동안의 이벤트는 모으지 않는다. 보안 로그를 지우면 번호가 처음으로 돌아갈 수 있으므로 다시 시작한다. `wevtutil qe Security /f:xml`의 출력은 이벤트 사이에 줄바꿈이 없고 UTF-8이 아닐 수 있어 읽지 못한다.

기본 규칙은 `src_ip`로 묶으므로 IP가 없는 실패를 세지 않는다. 필요하면 [규칙](#탐지-규칙)을 더 만든다.

| 세지 않는 실패 | `query` | `group_by` |
|---|---|---|
| Windows NTLM 로그온처럼 `IpAddress`가 `-`인 4625 | `category=authentication action=failure event_code=4625 src_ip=""` | `attributes.workstation`이나 `username` |
| Linux의 su, sudo, 콘솔 로그인 | `category=authentication action=failure event_code="" src_ip=""` | `username` |
| IP 대신 호스트 이름만 남은 줄 | `category=authentication action=failure attributes.src_host!=""` | `attributes.src_host` |
| 도메인 컨트롤러에만 남은 실패: Kerberos의 틀린 비밀번호 | `category=authentication event_code=4771` | `src_ip` |
| 도메인 컨트롤러에만 남은 실패: Kerberos의 없는 계정 등 | `category=authentication event_code=4768 attributes.status!=0x0` | `src_ip` |
| 도메인 컨트롤러에만 남은 실패: NTLM | `category=authentication event_code=4776 attributes.status!=0x0` | `attributes.workstation`이나 `username` |

4768과 4776은 성공도 같은 번호라 `status`로 고른다. `attributes.workstation`은 접속한 쪽이 보낸 이름이라 바꿀 수 있다.

그 밖의 한계:

- **세지 못하는 실패:** 공개 키 전용 서버의 접속 시도, PAM이 안내 문구를 함께 낸 keyboard-interactive, sudo에서 틀린 뒤 맞게 입력했거나 권한이 없는 사용자가 틀린 비밀번호, 옛 syslogd의 `last message repeated N times`. sudo-rs는 실패 횟수를 남기지 않아 비밀번호 실패를 모두 세지 못한다.
- **잘못 셀 수 있는 것:** sshd, su, sudo가 아닌 프로그램이 여러 PAM 모듈을 쓰면 다음 모듈로 성공해도 `pam_unix`의 실패를 센다. 4624에는 서비스의 로그온도 있다(`attributes.logon_type`으로 구분한다). `logger -t sshd`로 만든 줄은 구분할 수 없다.
- **자르는 값:** 1,024바이트를 넘는 필드. 이벤트가 256KiB를 넘거나 4KiB보다 긴 반복 줄이면 `message`도 자른다.
- **이전 버전으로 되돌리기:** 먼저 상태 파일의 `offset`과 `end`가 같은지 확인한다. 다르면 남은 묶음을 일반 텍스트로 다시 보내 중복된다.

#### ECS 이벤트

`-format ecs`는 한 줄에 JSON 객체 하나인 [Elastic Common Schema](https://www.elastic.co/docs/reference/ecs) 이벤트를 읽는다. `{"source":{"ip":"..."}}`와 `{"source.ip":"..."}`를 모두 받고 섞여 있어도 된다. 뜻은 ECS 9.6.0을 기준으로 했다.

`event.category`, `event.outcome`, `source.ip`, `user.name` 등이 이미 채워진 이벤트를 받는 형식이며, 원래 로그를 해석해 채우지는 않는다. Winlogbeat 8 이상과 Filebeat의 모듈은 `event.category`, `source.ip`, `user.name`을 [Elasticsearch의 ingest 파이프라인](https://www.elastic.co/docs/reference/beats/winlogbeat/load-ingest-pipelines)에서 채운다. 그래서 `output.file`로 바로 쓴 파일을 읽으면 저장은 되지만 **기본 규칙 "반복 로그인 실패"가 울리지 않는다**. Windows 로그인은 [`windows-security`](#인증-로그), sshd는 [`linux-auth`](#인증-로그)를 쓴다.

```sh
go run ./cmd/collector -format ecs -file events.ndjson -state ecs.state.json -source my-app
```

| 정규화 필드 | ECS 필드 | 규칙 |
|---|---|---|
| `timestamp` | `@timestamp` | 시간대가 있는 RFC 3339 시각만 읽는다 |
| `message` | `message` | 없으면 줄 전체(16KiB까지) |
| `host` | `host.name` | 없으면 `host.hostname`, 둘 다 없으면 비운다 |
| `src_ip`, `dst_ip` | `source.ip`, `destination.ip` | IP가 아니면 비운다. `%eth0` 같은 zone은 뗀다 |
| `username`, `process_name`, `event_code` | `user.name`, `process.name`, `event.code` | |
| `tags` | `tags` | API가 받지 않는 태그가 하나라도 있으면 모두 `attributes`에 둔다 |
| `category` | `event.category` | 여러 값에 `authentication`이나 `malware`가 있으면 그것(둘 다면 `authentication`), 없고 여럿이면 비운다 |
| `action` | `event.outcome`, `event.type` | 아래 표 |
| `source_type` | | `category`가 `authentication`이면 `auth`, 아니면 `-source-type` |
| `source` | | `-source` |
| `severity` | | `action=failure`인 인증은 3, 나머지는 1 |

| `category` | 조건 | `action` |
|---|---|---|
| `authentication` | `event.outcome`이 `success`나 `failure`이고, `event.kind`가 없거나 `event`이고, `event.type`에 `end`, `change`, `creation`, `deletion`이 없음. `success`이면 `denied`도 없음(막는 데 성공했다는 뜻이다) | `success`, `failure` |
| 그 밖 | `event.type`에 `denied`만 있거나 `allowed`만 있고, `event.outcome`이 없거나 `success`이고, `event.kind`가 없거나 `event`나 `alert` | `blocked`, `allowed` |

- **`attributes`에 남는 것:** 나머지는 모두 ECS 이름으로 남아 `attributes.source.port=50000`처럼 찾는다. 그대로 옮긴 값만 `attributes`에서 빠진다. `event.category`, `event.type`, `event.outcome`, `host.hostname`과 자르거나 옮기지 못한 값은 남는다. 배열은 `attributes.event.type="['denied']"`처럼 배열 전체로만 비교할 수 있다. `null`, 빈 객체, 비었거나 `null`뿐인 배열은 원문에만 남는다.
- **원문:** 이벤트 상세의 `raw`에 있는 `original`이 원래 줄의 JSON이다. 값 사이의 공백은 빠지고 올바르지 않은 UTF-8은 `U+FFFD`로 바뀌므로 파일의 줄과 바이트가 같지는 않다.
- **심각도를 옮기지 않는 이유:** `event.severity`는 제품마다 범위가 다르고 `log.level`은 자유로운 문자열이다. 그래서 기본 규칙 "치명 이벤트"는 ECS 이벤트를 찾지 못한다. 필요하면 제품에 맞춰 `attributes.event.severity=...` 규칙을 만든다.
- **`event.action`을 옮기지 않는 이유:** 만든 쪽이 정하는 값이다. "차단했을 것"이라는 문장을 넣는 제품도 있다. 악성코드를 차단했어도 `event.type`에 `denied`를 넣지 않는 제품의 이벤트는 `action`이 비어 기본 규칙이 세지 않는다. `category=malware attributes.event.action=...` 규칙을 만든다.
- **이름이 겹치거나 값이 여럿일 때:** 겹친 이름의 값은 배열로 합친다. 정규화 필드로 옮길 배열은 모두 같은 값일 때만 옮기고, 아니면 비우고 `attributes`에 배열로 남긴다. 64비트를 넘는 수는 문자열로 남긴다.
- **읽을 수 없는 줄:** JSON 객체가 아니거나 `@timestamp`가 없거나 틀린 줄, 이름을 펼치면 너무 커지는 줄은 일반 텍스트로 보낸다. 이때 시각은 읽은 시각이다. 30일보다 오래됐거나 24시간 넘게 앞선 이벤트는 거부되고 위치와 이유가 로그에 남는다.
- **다 담을 수 없을 때:** 원문을 함께 담아 256KiB나 중첩 32단계를 넘거나 `attributes`를 저장할 수 없으면 `original`, `attributes` 순으로 하나를 빼고, 그래도 안 되면 정규화 필드와 `message`의 앞 16KiB만 보낸다. 뺀 것은 `parts dropped` 경고에 남는다. 원문은 대략 줄이 120KiB를 넘으면 빠진다.
- **시도 하나를 여러 번 셀 수 있는 경우:** 원본이 시도 하나를 실패 이벤트 여러 개로 남기면 그만큼 센다. ingest 파이프라인을 거친 이벤트라면 Filebeat의 `system` 모듈은 sshd의 `Invalid user`와 `Failed password`를 모두, Winlogbeat는 4625와 함께 도메인 컨트롤러의 4771과 4776도 실패로 남긴다.
- **재전송:** ECS의 `event.id`는 `attributes`에만 남기며 중복 확인에 쓰지 않는다. 같은 이벤트가 파일에 두 번 있으면 두 번 저장된다.
- **이전 버전으로 되돌리기:** `ecs`를 모르는 버전은 이 상태 파일로 시작하지 않는다. `text`로 읽으면 ECS 줄이 모두 거부되므로, 상태 파일을 그대로 두고 이 형식을 아는 버전으로 돌아올 때까지 수집을 멈춘다.

### Syslog 수집

`cmd/syslog`는 Syslog를 TCP와 UDP로 받아 bulk API로 보낸다. **이 PC 안에서 보낸 것만 받는다.** 다른 장비에서는 보낼 수 없고, `-listen`에 `127.0.0.1`이나 `::1` 같은 loopback이 아닌 주소를 주면 시작하지 않는다. Compose에는 들어 있지 않아 Go로 실행한다. [수집 토큰](#계정과-수집-토큰)은 `MINISIEM_INGEST_TOKEN` 환경 변수로만 받는다.

> [!WARNING]
> - 메시지 전체가 그대로 저장되고 로그인한 모든 사용자가 검색할 수 있다. 개인정보, 비밀번호, 토큰이 든 로그는 보내지 않는다.
> - Syslog에는 인증이 없다. 이 PC의 모든 프로그램과 사용자가 메시지를 보낼 수 있으며, 시각, `host`, `process_name`, 심각도, 본문은 보낸 쪽이 적은 값이다. 가짜 sshd 줄로 로그인 실패를 만들거나 PRI의 심각도 0으로 "치명 이벤트" Alert를 만들 수 있다. 믿을 수 없는 프로그램이 도는 PC에서는 쓰지 않는다.

```sh
go run ./cmd/syslog
```

| 옵션 | 기본값 | 설명 |
|---|---|---|
| `-listen` | `127.0.0.1:5514` | TCP와 UDP로 함께 받을 주소. 이름을 주면 IP 하나로 바꿔 확인하고 그 IP에서만 받는다 |
| `-url` | `http://127.0.0.1:8080` | API 주소. 계정이나 쿼리는 넣을 수 없다 |

**보내기.** util-linux의 `logger`로 시험한다. TCP와 UDP(`--udp`), `--rfc3164`, `--octet-count`를 CI의 Ubuntu에서 확인했다. 아래를 다섯 번 실행하면 기본 규칙 "반복 로그인 실패"가 울린다.

```sh
logger --server 127.0.0.1 --port 5514 --tcp -p authpriv.info -t sshd 'Failed password for root from 192.0.2.1 port 50000 ssh2'
```

rsyslog에서 보내는 설정이다. rsyslog 문서를 보고 적었고 **실제 rsyslog로는 확인하지 않았다**. 큐와 재시도를 켜 두지 않으면 이 프로그램이나 API가 멈춘 동안 rsyslog가 메시지를 버리거나 다른 로그까지 늦출 수 있다. 이 큐는 메모리에 기본 약 1,000건을 담고([버전마다 다를 수 있다](https://www.rsyslog.com/doc/rainerscript/queue_parameters.html)) 넘치면 버린다. 더 담으려면 `queue.size`를 정한다. 오래 멈춰 있었으면 rsyslog가 재시도 간격을 늘려, 다시 켠 뒤 보내기까지 [최대 30분](https://www.rsyslog.com/doc/configuration/actions.html) 걸릴 수 있다. `action.resumeIntervalMax`로 줄인다.

```text
auth,authpriv.* action(type="omfwd" target="127.0.0.1" port="5514" protocol="tcp" TCP_Framing="octet-counted"
                       template="RSYSLOG_SyslogProtocol23Format" queue.type="LinkedList" action.resumeRetryCount="-1")
```

**형식.** [RFC 5424](https://www.rfc-editor.org/rfc/rfc5424)와 [RFC 3164](https://www.rfc-editor.org/rfc/rfc3164)를 메시지마다 구분한다. RFC 3164의 자리에 RFC 3339 시각을 쓴 것도 읽는다. TCP에서는 앞에 길이를 붙이는 방식과 줄바꿈으로 나누는 방식([RFC 6587](https://www.rfc-editor.org/rfc/rfc6587))을 모두 받는다. 어느 쪽인지는 연결의 첫 메시지로 정하고 바꾸지 않으므로 한 연결에 섞어 보내지 않는다. 첫 메시지가 끊긴 조각처럼 길이나 PRI로 시작하지 않으면 끝까지 줄바꿈으로 나누며, 그 연결에서는 길이를 붙인 메시지를 해석하지 못한다. 줄바꿈은 LF와 CRLF만 알아보며, NUL로 끝내는 장비는 지원하지 않는다. UDP는 datagram 하나가 메시지 하나다.

| 정규화 필드 | 값 |
|---|---|
| `timestamp` | 메시지의 시각. 아래의 시각 규칙을 따른다 |
| `source_type`, `source` | 로그인 기록이면 `auth`, 아니면 `application`. `source`는 항상 `syslog` |
| `host`, `process_name` | HOSTNAME, APP-NAME(RFC 3164에서는 `[번호]`를 뺀 TAG) |
| `severity` | 아래 표. 로그인 기록은 `linux-auth`와 같이 실패 3, 나머지 1 |
| `message` | 본문. 본문이 없으면 메시지 전체 |
| `src_ip` | sshd 등의 본문에 있는 접속한 주소만 넣는다. 메시지를 보낸 주소는 공격의 출발지가 아니라 `attributes`에 둔다 |
| `attributes.syslog.facility`, `.severity` | PRI의 두 값(0~23, 0~7) |
| `attributes.syslog.procid`, `.msgid`, `.structured_data` | RFC 5424의 값. `procid`는 TAG의 번호이기도 하다. structured data는 원문을 문자열 하나로 남긴다. 이름을 보낸 쪽이 정해, 펼치면 이름이 겹쳐 거부될 수 있다 |
| `attributes.syslog.transport`, `.sender` | `tcp`나 `udp`, 보낸 주소와 포트 |

이벤트 상세의 `raw`에 있는 `original`이 받은 메시지 전체다.

| Syslog 심각도 | 이벤트 `severity` |
|---|---|
| 0 emerg | 5 |
| 1 alert, 2 crit | 4 |
| 3 err | 3 |
| 4 warning | 2 |
| 5 notice, 6 info, 7 debug, PRI 없음 | 1 |

기본 규칙 "치명 이벤트"는 `severity=5` 한 건으로 울린다. alert와 crit은 sshd가 연결 하나를 오류로 끝낼 때도 쓰는 값이라 4로 둔다.

- **로그인 기록:** sshd, su, sudo, PAM의 줄은 [`linux-auth`](#인증-로그)와 같은 줄만 같은 필드로 센다. `message repeated N times`도 같다. PRI가 없거나 RFC 3164에 시각이 없으면 프로그램을 알 수 없어 해석하지 않는다. collector와 rsyslog로 같은 로그를 함께 보내면 두 번 세므로 하나만 쓴다.
- **시각:** 연도와 시간대가 없는 RFC 3164의 시각은 [`linux-auth`](#인증-로그)와 같이 이 PC의 시간대로 정한다. UTC로 도는 컨테이너처럼 시간대가 다른 곳에서 보내면 몇 시간 어긋나 탐지에서 빠질 수 있으므로 RFC 5424로 보낸다. 시각이 없거나(`-`) 읽을 수 없으면 받은 시각이다. 29일보다 오래됐거나 23시간 넘게 앞선 시각도 받은 시각으로 바꾸고 적힌 시각을 `attributes.syslog.timestamp`에 남긴다. 그대로 보내면 API가 거부할 수 있어서다. 그래서 아주 오래된 로그인 실패를 다시 보내면 지금 일어난 일로 센다.
- **읽을 수 없는 메시지:** 형식이 틀리면 버리지 않고 전체나 PRI 뒤를 `message`에 넣는다. JSON도 본문으로만 넣고 필드로 읽지 않는다. UTF-8이 아닌 글자는 `U+FFFD`로 바꾼다. 빈 메시지는 넘어간다.
- **긴 메시지와 끊긴 메시지:** 32KiB를 넘으면 32KiB씩 여러 이벤트로 나눈다. 나눈 것과, 길이만큼 오지 않았거나 끝나기 전에 연결이 끊긴 것에는 `attributes.syslog.partial=true`를 붙이고 로그인 기록으로 해석하지 않는다. 줄바꿈 없이 정상으로 닫은 마지막 줄은 온전한 메시지로 본다. 제어 문자가 많아 이벤트가 256KiB를 넘으면 `original`을 뺀다.
- **길이가 틀렸을 때:** 길이가 실제보다 크면 뒤의 메시지가 합쳐진다. 작으면 남은 조각을 줄바꿈까지 `partial=true`로 저장하고 해석하지 않으며, 그다음 줄부터 다시 길이를 찾는다. 조각의 수는 `wrong message length`에 남긴다. 줄바꿈이 32KiB 안에 없거나 1분 안에 오지 않으면 거기까지 저장하고 연결을 닫는다. 읽지 않은 메시지는 사라지고 셀 수 없다.
- **줄바꿈으로 나누는 방식의 한계:** 본문에 줄바꿈이 있으면 그 뒤가 새 메시지가 된다. 원래 로그에 남이 쓴 글이 들어가면 가짜 메시지를 끼워 넣을 수 있으므로, 보내는 프로그램이 지원하면 길이를 붙이는 방식을 쓴다.

**유실**

- 메시지는 메모리에만 쌓는다. **받은 뒤 저장되기 전에 프로그램이 갑자기 끝나면 사라지고, 몇 건인지 알 수 없다.** 보낸 쪽은 전달된 것으로 안다. 빠지면 안 되는 로그는 파일로 남겨 [collector](#로그-파일-수집)로 읽는다.
- 1초 동안 모아 보내고, 몰리면 약 1만 건이나 4MiB마다 바로 보낸다. 요청은 한 번에 하나다. 실패하면 같은 키와 같은 본문으로 끝없이 다시 보내므로 응답만 받지 못했으면 중복되지 않는다. [재시도](#재시도)의 드문 예외는 같다.
- 401과 403이면 `check the ingest token` 경고를, 404 같은 응답이면 `send failed` 경고를 남기고 버리지 않고 기다린다. 토큰이나 주소를 바꾸려면 다시 실행해야 하며 그때 쌓인 것은 사라진다.
- API가 멈추면 TCP는 256건까지 쌓고 읽기를 멈춰 보내는 쪽을 기다리게 한다. UDP는 20,000건이나 16MiB까지 쌓고 버리며, 버린 수를 10초마다 `udp queue full, messages dropped`에 남긴다. 운영체제의 버퍼가 넘쳐 버려진 UDP는 셀 수 없다(Linux는 `/proc/net/udp`의 `drops`에 있다).
- API가 거부한 수는 `events rejected and lost`에, DB가 값을 받지 않아(422) 버린 묶음은 `batch refused by the database`에 남긴다.
- Ctrl+C를 누르면 새 연결과 UDP를 받지 않고 남은 것을 15초 동안 보낸다. TCP는 이미 온 메시지를 5초까지 마저 읽되 1초 동안 조용한 연결은 먼저 끊는다. 이렇게 끊은 열린 연결의 수를 `open connections closed`에 남긴다. 그 연결에 읽지 않은 메시지가 있었는지는 알 수 없다. 자리를 기다리던 연결처럼 아직 받지 않은 연결의 메시지도 사라지며, 이 수에 들지 않는다. 보내던 요청의 응답은 20초까지 더 기다린다. 보내지 못한 것이 있으면 `messages lost`에 수를 남기고 종료 코드 1로 끝난다. 이미 저장됐지만 응답을 받지 못한 것도 이 수에 들 수 있다. 운영체제의 버퍼에 있던 것은 세지 못한다. 한 번 더 누르면 바로 끝난다.
- TCP 연결은 64개까지 받고, 더 오면 자리가 날 때까지 기다리게 한다. 1시간 동안 쉬거나 메시지 하나를 1분 안에 끝내지 못한 연결은 닫는다. 닫힌 것을 모르고 보낸 첫 메시지는 사라질 수 있다.

## 이벤트 검색

브라우저에서 `http://127.0.0.1:8080/#/search`를 연다. 검색식과 기간은 주소에 남아 새로고침, 뒤로 가기, 링크 공유에 쓸 수 있다. 시각은 브라우저의 시간대로 보인다. 이벤트의 시각을 누르면 상세가 열리고, 상세나 분포의 값을 누르면 검색 조건에 더해진다. "최근 1시간" 같은 기간은 이때도 현재를 기준으로 다시 잡는다.

막대그래프의 막대를 누르거나 Enter를 치면 검색식은 그대로 두고 그 구간만 찾는다. 기간은 직접 지정이 되고, 첫 막대와 끝 막대는 찾던 기간의 밖으로 나가지 않는다. 그렇게 연 결과에는 "이전 기간으로"가 있어 좁히기 전의 검색으로 돌아간다. 이 버튼은 막대에서 온 history 항목에만 있어, 같은 주소를 새 탭에서 열거나 공유받으면 없다. 구간이 1초이면 더 좁힐 수 없고, 결과가 1건 이하이거나 구간이 하나뿐이면 막대그래프를 그리지 않는다.

결과를 내려도 표의 열 이름과 분포는 머리글 아래에 붙어 있다(창 폭 721px 이상). 열 이름은 표가 자리에 다 들어올 때만 붙는다. 열을 많이 골랐거나 창이 좁아 표가 가로로 스크롤되면 붙지 않는다. 기본 열은 1280px 이상에서 붙는다.

Search와 Alerts는 "검색"·"조회"를 눌러야 조건이 적용된다. 폼의 값이 화면에 있는 결과를 만든 조건과 다르면 바뀐 입력란과 결과 요약 줄에 알린다. 값을 되돌리거나 조회가 끝나면 사라진다.

"CSV 받기"와 "JSON 받기"는 화면에 보이는 검색의 처음부터 끝까지를 그 기간 그대로 파일로 저장한다.

- 한 번에 5만 건, 100MiB까지다. 여기서 멈추거나, 시각이 아닌 필드로 정렬한 이벤트가 1,000건을 넘거나, 받는 동안 들어온 이벤트가 빠지면 화면에 저장한 건수와 전체 건수를 알리고 파일 이름에 `-partial`을 붙인다. `stats`의 `by`는 1,000개 그룹(결과가 너무 크면 더 적게)까지이고, 더 있는지는 API가 알려 주지 않아 그렇게 표시한다. 이벤트가 계속 들어오는 기간은 다시 받아도 빠지므로 끝 시각을 몇 분 앞으로 잡는다.
- JSON은 API의 `items`를 원문 그대로 이은 배열이다.
- CSV는 BOM이 있는 UTF-8이고 모든 이벤트 필드가 들어 있다. `tags`와 `attributes`는 한 칸에 JSON으로 담는다. 공백과 제어 문자를 뺀 첫 글자가 `=`, `+`, `-`, `@`(전각 포함)인 값은 Excel이 수식으로 실행하지 않게 앞에 `'`를 붙인다. 원래 값은 JSON에서 확인한다.
- CSV는 쉼표로 구분해 연다. 세미콜론이나 탭으로 나누면 값 중간이 다른 칸이 되어 수식으로 실행될 수 있다.
- Excel은 CSV를 열 때 긴 수나 앞의 0을 바꾸고 32,767자를 넘는 칸을 자른다. 값을 그대로 다루려면 JSON을 쓴다.

"저장된 검색"을 펼치면 지금 입력한 검색식과 기간에 이름을 붙여 저장하고, 목록에서 골라 바로 실행하고, 지울 수 있다. API는 [저장된 검색](#저장된-검색)에 있다.

아래는 화면이 쓰는 API다.

`POST /api/v1/events/search`에 `Content-Type: application/json`으로 보낸다. 문법은 [검색 문법](docs/SEARCH_SYNTAX.md)에 있다. 아래 `from`과 `to`는 이벤트가 있는 기간으로 바꾼다. 그대로 보내면 0건일 수 있다.

```sh
curl -b .minisiem-cookie -H 'Content-Type: application/json' http://127.0.0.1:8080/api/v1/events/search -d '{
  "query": "source_type=auth severity>=3 \"failed password\"",
  "from": "2026-12-24T00:00:00Z", "to": "2026-12-24T01:00:00Z", "page_size": 2}'
# {"items":[{"id":"...","timestamp":"2026-12-24T00:41:07.12Z",...}],"total":8,"took_ms":41,"next_cursor":"AeNp...",
#  "histogram":{"interval_seconds":30,"buckets":[{"start":"2026-12-24T00:00:00Z","count":0},...]},
#  "facets":{"severity":[{"value":3,"count":8}],"source_type":[...],"action":[...]}}
```

| 필드 | 설명 |
|---|---|
| `query` | 검색식. 비우면 전체다 |
| `from`, `to` | 필수. RFC 3339. `from`은 포함하고 `to`는 포함하지 않는다. 최대 30일이며 밀리초 아래는 버린다 |
| `page_size` | 1~1,000, 기본 100. 검색식에 `\| limit`이 있으면 쓰지 않는다 |
| `cursor` | 앞 응답의 `next_cursor`. `query`, `from`, `to`는 처음 요청과 같아야 한다. `page_size`는 바꿔도 된다 |

- `items`는 이벤트 목록이다. 값이 없는 필드는 빠지고 `raw`는 상세 조회에만 있다. `stats count by`는 `{"key":...,"count":...}`(IP가 없는 그룹의 `key`는 `null`), `stats count`는 `{"count":...}` 하나다. `stats dc()`는 `count` 대신 `dc`에 서로 다른 값의 수를 담는다.
- `total`, `histogram`, `facets`는 페이지와 관계없이 조건에 맞는 이벤트 전체를 센다. `total`은 히스토그램의 합과 같다. 히스토그램은 빈 구간도 포함해 최대 121개이고, UTC 눈금에 맞추므로 첫 구간이 `from`보다 앞서 시작할 수 있다. facet은 상위 10개다.
- `next_cursor`는 시각으로 정렬한 목록에 다음 페이지가 있을 때만 있다. `| limit`, 다른 필드 정렬, 집계에서는 항상 `null`이다. 이 결과가 상한에서 잘렸는지는 따로 알리지 않는다.
- 두 번 저장된 이벤트는 목록과 건수에 두 번 나온다.
- `attributes`와 `raw`의 수는 저장된 그대로 응답한다. 2^53을 넘는 수는 JavaScript의 `JSON.parse`에서 값이 달라진다.
- `{"a":1,"a.b":2}`처럼 이름과 경로가 겹치는 `attributes`는 `a`가 두 번 있는 JSON으로 응답한다. JavaScript에서는 그중 하나가 사라진다. 원문은 상세 조회의 `raw`에 있다.

`GET /api/v1/events/{id}`는 이벤트 하나를 `raw`까지 돌려준다. 목록에서 받은 `timestamp`를 `?timestamp=`로 함께 넘기는 것이 좋다. 그 시각만 읽어 빠르다. 없으면 최근 30일에서 찾으므로, 보관 기간이 지났지만 아직 지워지지 않은 이벤트는 목록에 있어도 404가 된다. 두 번 저장된 이벤트는 먼저 수집된 것 하나만 나온다.

| 상태 | `code` | 뜻 |
|---|---|---|
| 400 | `invalid_query` | 검색식 오류. `details`에 `position`(1부터 세는 문자 위치)과 `reason`이 있다 |
| 400 | `invalid_request`, `invalid_time`, `invalid_time_range`, `invalid_page_size`, `invalid_cursor`, `invalid_id` | 요청을 고친다 |
| 404 | `event_not_found` | 그 id의 이벤트가 없다 |
| 422 | `result_too_large` | 결과가 32MiB, 또는 JSON으로 바꾼 `items`가 40MiB를 넘는다. `page_size`나 `limit`을 줄인다. 커서는 그대로 쓸 수 있다 |
| 429 | `too_many_requests` | 검색, 상세 조회, 규칙 평가, Alert의 근거 조회, 대시보드를 합쳐 DB에서 동시에 3개까지 실행하고, 응답을 다 받지 않은 요청까지 6개를 받는다. `Retry-After` 뒤에 보낸다 |
| 503 | `search_timeout` | 9초 안에 끝나지 않았다. 기간을 좁히거나 조건을 더한다 |
| 503 | `search_memory_limit` | 쿼리 하나의 상한 256MiB를 넘었거나 DB의 메모리가 부족하다. 기간이나 `page_size`를 줄인다 |
| 500 | `internal_error` | 저장된 값을 JSON 응답으로 만들지 못했다 |
| 503 | `search_failed` | DB 오류. 원인은 API 로그의 `event search failed`에서 `cause`로 확인한다 |

본문 오류(408, 413, 415)와 405는 수집과 같다. 대표 쿼리의 실행 계획은 [검색 쿼리의 실행 계획](docs/SEARCH_PLANS.md)에 있다.

### 저장된 검색

검색식과 기간에 이름을 붙여 PostgreSQL에 저장한다. 로그인한 모두가 같은 목록을 보고 지울 수 있다. 수정은 없다. 지우고 다시 저장한다.

| 경로 | 기능 |
|---|---|
| `GET /api/v1/saved-searches` | 모두 이름순으로 `{"items":[...]}`에 담는다 |
| `POST /api/v1/saved-searches` | 저장. 201 |
| `DELETE /api/v1/saved-searches/{id}` | 삭제. 204 |

```sh
curl -b .minisiem-cookie -H 'Content-Type: application/json' http://127.0.0.1:8080/api/v1/saved-searches -d '{
  "name": "IP별 로그인 실패", "query": "category=authentication action=failure | stats count by src_ip", "range": "24h"}'
# {"id":"...","name":"IP별 로그인 실패","query":"...","range":"24h","created_at":"2026-12-24T01:00:00Z"}
```

| 필드 | 설명 |
|---|---|
| `name` | 1~200바이트. 앞뒤 공백은 지운다. 대소문자가 다르면 다른 이름이다 |
| `query` | 검색식. `\| stats`, `\| sort`, `\| limit`도 쓸 수 있다. 4,096바이트까지. 비우면 전체다 |
| `range` | 필수. `15m`, `1h`, `4h`, `24h`, `7d`, `30d`는 실행할 때의 시각에서 센다. `custom`은 `from`과 `to`의 시각 그대로다 |
| `from`, `to` | `custom`에서만 쓰고 이때는 필수다. 기준은 검색과 같다 |

- 100개까지 저장한다. 동시에 저장하면 그 요청 수만큼 조금 넘을 수 있다.
- 검색식은 저장할 때만 검증한다. 업그레이드로 문법이 바뀌어 틀리게 된 식도 목록에 보이고, 실행하면 검색식 오류가 나온다.

| 상태 | `code` | 뜻 |
|---|---|---|
| 400 | `invalid_query`, `invalid_time`, `invalid_time_range` | 검색과 같다 |
| 400 | `invalid_saved_search` | 이름이나 `range`가 틀렸다. `details.errors`에 필드마다 `field`와 `message`가 있다 |
| 400 | `invalid_request`, `invalid_id` | 모르는 필드가 있거나 JSON 객체가 아니다. id가 UUID가 아니다 |
| 404 | `saved_search_not_found` | 그 id의 저장된 검색이 없다 |
| 409 | `saved_search_exists` | 같은 이름이 있다. 있던 것은 바뀌지 않는다 |
| 409 | `saved_search_limit` | 이미 100개다. 쓰지 않는 것을 지운다 |
| 503 | `saved_search_store_failed` | PostgreSQL이 2초 안에 처리하지 못했다. 바꾸는 요청이었다면 반영됐는지 확인한다. 이때도 검색은 된다. 원인은 API 로그의 `saved search request failed`에서 `cause`로 확인한다 |

## 탐지 규칙

규칙은 최근 `window_seconds` 동안 `query`에 맞는 이벤트를 `group_by`의 값마다 세어 `threshold`건 이상이면 탐지한다. `distinct_field`가 있으면 이벤트 수 대신 그 필드의 서로 다른 값의 수를 비교한다. 켜진 규칙은 worker가 `schedule_seconds`마다 실행해 Alert를 만들고, `run`으로 직접 실행할 수도 있다.

브라우저에서는 `http://127.0.0.1:8080/#/rules`에서 한다. 새 규칙은 꺼진 상태로 저장되므로 미리보기로 확인한 뒤 켠다.

- 목록은 스스로 갱신하지 않는다. "새로 고침"을 누른다. 켜진 규칙이 `2 × (schedule_seconds + 30)`초 넘게 실행되지 않았으면 마지막 실행이 성공이어도 "멈춤"으로 보인다. 켠 규칙은 켠 때부터 세지만, 켠 시각은 켠 그 페이지만 안다. 오래 꺼 둔 규칙을 켠 직후 페이지를 새로 읽거나 다른 사용자가 보면 첫 실행이 끝날 때까지 "멈춤"으로 보인다.
- "지금 실행…"은 확인 창에서 "실행"을 눌러야 실행한다. 꺼진 규칙도 실행하고, 만든 Alert는 지울 수 없다. 실행 직전에도 규칙을 다시 읽어, 다른 곳에서 고쳤거나 다시 읽지 못하면 실행하지 않고 알린다. 다시 읽은 때부터 실행할 때까지의 짧은 틈에 바뀐 것은 막지 못한다.
- 미리보기와 실행은 저장된 규칙으로만 한다. 고친 내용은 먼저 저장해야 한다. 그룹이 1,000개를 넘어 잘렸는지는 이 결과에만 나오고 목록에는 나오지 않는다.
- 규칙 하나는 저장, 켜기와 끄기, 미리보기, 실행, 삭제를 한 번에 하나씩만 한다. 진행 중이면 화면을 옮겨도 다른 것을 누를 수 없고 무엇을 하는 중인지 보인다. 떠난 뒤에 실패하면 어느 화면에서든 알린다.
- 저장하거나 켜기 직전에 규칙을 다시 읽어, 화면을 연 뒤 다른 곳에서 고쳤으면 덮지 않고 알린다. 다시 읽은 때부터 저장할 때까지의 짧은 틈에 바뀐 것은 막지 못한다.
- 저장하지 않고 다른 화면으로 가도 입력한 내용은 남는다. 페이지를 새로 고치거나 탭을 닫으면 사라진다.

아래는 화면이 쓰는 API다.

| 경로 | 기능 |
|---|---|
| `GET /api/v1/rules` | 모든 규칙을 만든 순서로 `{"items":[...]}`에 담는다 |
| `POST /api/v1/rules` | 생성. 201 |
| `GET`, `PUT`, `DELETE /api/v1/rules/{id}` | 조회, 전체 교체, 삭제(204). 삭제해도 Alert는 남는다 |
| `POST /api/v1/rules/{id}/preview` | 저장된 규칙을 지금 평가한 결과만 돌려준다. 아무것도 저장하지 않는다 |
| `POST /api/v1/rules/{id}/run` | 지금 평가해 Alert와 실행 이력을 기록한다. 꺼진 규칙도 실행할 수 있다 |

```sh
curl -b .minisiem-cookie -H 'Content-Type: application/json' http://127.0.0.1:8080/api/v1/rules -d @- <<'EOF'
{
  "name": "반복 로그인 실패", "description": "", "enabled": true, "query": "category=authentication action=failure",
  "window_seconds": 300, "threshold": 5, "group_by": "src_ip", "severity": 4, "cooldown_seconds": 600, "schedule_seconds": 15}
EOF
# {"id":"...",...,"created_at":"2026-12-24T01:00:00Z","updated_at":"2026-12-24T01:00:00Z","last_run":null}

curl -b .minisiem-cookie -X POST http://127.0.0.1:8080/api/v1/rules/<id>/preview
# {"from":"2026-12-24T00:56:00Z","to":"2026-12-24T01:01:00Z","detections":[{"group_key":"src_ip=10.0.0.8","event_count":5,
#  "first_seen":"...","last_seen":"...","evidence_event_ids":["..."]}],"truncated":false}
```

| 필드 | 설명 |
|---|---|
| `name`, `description` | 1~200바이트, 4,096바이트까지. `description`은 생략할 수 있다 |
| `enabled` | 필수 |
| `query` | 검색식의 조건만 쓴다. `\|` 뒤의 명령은 거부한다. 조건이 하나 이상 있어야 한다 |
| `window_seconds` | 86,400(1일)까지. `2 × (schedule_seconds + 30)` 이상이어야 한다. 짧으면 실행 사이의 이벤트를 놓친다 |
| `threshold` | 이벤트 수나 서로 다른 값의 수의 최솟값. 1 이상 |
| `group_by` | `stats count by`에 쓸 수 있는 필드. 비우면 전체를 한 그룹으로 센다 |
| `distinct_field` | 서로 다른 값을 셀 필드. `stats dc()`에 쓸 수 있는 필드이고 `group_by`와 달라야 한다. 비우거나 빼면 이벤트 수를 센다. `severity`면 `threshold`는 5까지다 |
| `severity` | 만들 Alert의 심각도, 1~5 |
| `cooldown_seconds` | 2,592,000(30일)까지. `window_seconds` 이상이어야 한다. 짧으면 새 이벤트가 없어도 같은 이벤트로 Alert가 되풀이된다. Alert를 만든 뒤 이 시간 동안은 같은 그룹의 Alert를 새로 만들지 않고 갱신한다 |
| `schedule_seconds` | 실행 간격. 1~43,170 |
| `single_alert` | `true`면 억제 시간 안에 걸린 그룹을 [Alert 하나에 모은다](#규칙당-alert-하나). `group_by`가 있어야 한다. 빼면 `false`이고 그룹마다 Alert를 만든다 |

- 평가 구간은 `from`을 포함하고 `to`를 포함하지 않는다. `to`는 PostgreSQL의 현재 시각이다.
- 발생한 뒤 `window_seconds`보다 늦게 도착한 이벤트는 저장되고 검색되지만 탐지되지 않는다.
- 실패하거나 취소된 실행은 예정된 실행을 미루지 않는다. 예정이 이미 지났거나 가까우면 최대 60초 뒤로 잡는다.
- `group_by`의 값이 없는 이벤트는 세지 않는다. 건수(`distinct_field`가 있으면 서로 다른 값의 수)가 많은 그룹부터 1,000개까지 다루고, 더 있으면 `truncated`가 `true`다.
- `distinct_field`의 서로 다른 값은 [`stats dc()`](docs/SEARCH_SYNTAX.md#명령)와 똑같이 정확하게 센다. 값이 없는 이벤트는 이 수에만 들어가지 않고 `event_count`와 근거에는 들어간다. 결과의 `distinct_count`에 그 수가 있다.
- `PUT`은 전체 교체이므로 `distinct_field`를 빼면 이벤트 수를 세는 규칙이 된다. 이 필드가 생기기 전의 화면을 열어 둔 탭도 빼고 보내므로, 업그레이드한 뒤 새로 고친다.
- 같은 까닭으로 `PUT`에서 `single_alert`를 빼면 꺼진다. 지금 화면은 이 필드를 모르므로, API로 켠 규칙을 화면에서 저장하거나 켜고 끄면 `false`가 된다. 그룹을 모은 Alert의 상태도 아직 화면에서 바꿀 수 없고, 화면의 "관련 이벤트 검색"은 `group_key`가 필드 이름이라 틀린 조건으로 열린다. 화면이 지원할 때까지 켜지 않는 편이 낫다.
- `group_key`는 그룹의 이벤트를 다시 찾는 검색 조건이다(`src_ip=10.0.0.8`, `username="kim"`). NUL이 있거나 아주 긴 값은 `username sha256:...`처럼 전체 값의 해시로 바꾸며, 이 형식은 검색할 수 없다.
- `evidence_event_ids`는 최근 이벤트의 `id` 최대 100개다. 두 번 저장된 이벤트는 `event_count`에는 두 번, 여기에는 한 번 들어간다.
- `last_run`은 마지막으로 끝난 실행의 `started_at`, `finished_at`, `success`, `error_code`다. 없으면 `null`이다.
- `PUT`은 실행 중인 평가를 무효로 한다. 두 사람이 동시에 고치면 나중 것이 남는다.
- 명세 7.3의 기본 규칙 4개는 migration이 한 번만 넣는다. 고치거나 지워도 되살아나지 않는다. 두 번째 규칙은 꺼 둔 예제다. 서로 다른 IP의 수를 세지 못하던 버전에서 넣은 것은, 고치거나 켠 적이 없을 때만 업그레이드하면서 바로잡는다.

| 상태 | `code` | 뜻 |
|---|---|---|
| 400 | `invalid_rule` | `details.errors`에 필드마다 `field`와 `message`가 있다. 검색식 오류에는 `position`(1부터 세는 문자 위치)도 있다 |
| 400 | `invalid_request`, `invalid_id` | 모르는 필드가 있거나 JSON 객체가 아니다. id가 UUID가 아니다 |
| 404 | `rule_not_found` | 그 id의 규칙이 없다 |
| 409 | `rule_running` | 다른 곳에서 실행 중이다 |
| 409 | `rule_changed` | 실행하는 동안 규칙이 바뀌거나 지워져 결과를 버렸다 |
| 422 | `stored_rule_invalid` | DB에서 직접 고쳤거나 더 새로운 버전의 문법을 쓴 규칙처럼 저장된 내용을 해석할 수 없다 |
| 429 | `too_many_requests` | `preview`와 `run`은 검색과 같은 동시 실행 상한을 쓴다. `Retry-After` 뒤에 보낸다 |
| 503 | `evaluation_timeout`, `evaluation_memory_limit`, `evaluation_failed` | 평가가 요청을 받은 뒤 6.5초 안에 끝나지 않았거나, 쿼리의 메모리 상한 256MiB를 넘었거나, ClickHouse 오류다. `run`이면 실패한 실행으로 기록된다 |
| 503 | `rule_store_failed` | PostgreSQL이 2초 안에 처리하지 못했다. 바꾸는 요청이었다면 반영됐는지 확인한다. `run`의 결과를 기록하지 못했으면 규칙이 최대 20초 동안 `rule_running`일 수 있다 |

원인은 API와 worker 로그의 `rule request failed`, `rule evaluation failed`, `rule result not recorded`에서 `cause`로 확인한다.

### 규칙당 Alert 하나

`single_alert`가 `true`인 규칙은 임계치를 넘은 그룹을 Alert 하나에 모은다. 이 Alert는 `group_count`가 1 이상이고, 보통 Alert는 0이다. 그룹마다 위에서부터 처음 맞는 것을 따른다.

1. 그룹이 억제 중이고 그 Alert가 닫히지 않았으면 거기에 있는 그룹의 값을 갱신한다.
2. 그룹이 억제 중이고 그 Alert가 `closed`면 아무것도 하지 않는다.
3. 같은 `group_by`로 그룹을 모은 최신 Alert가 닫히지 않았고, 만든 지 `cooldown_seconds`가 지나지 않았고, 그룹이 1,000개 미만이면 거기에 더한다. 상태는 바꾸지 않는다.
4. 나머지는 모두 새 Alert 하나에 든다.

- 억제는 그룹마다 그 Alert에 더해진 때(`added_at`)부터 `cooldown_seconds` 동안이다.
- 닫은 뒤 새로 걸린 그룹은 새 Alert가 된다. 닫은 Alert에 있던 그룹은 저마다의 억제가 끝날 때까지 나오지 않는다.
- 설정을 바꾸면 억제 중이던 그룹이 새 방식으로 한 번 더 나온다. 켤 때는 Alert 하나, 끌 때는 그룹 수만큼이다.
- 이전 버전의 프로그램으로 되돌릴 때 DB는 그대로 둔다. 켜 둔 규칙은 그룹마다 Alert를 만들고, 이미 모은 Alert는 그룹 목록 없이 보인다.

### worker

`cmd/worker`는 실행할 때가 된 규칙을 PostgreSQL에서 하나씩 맡아 실행한다. 여러 개를 띄워도 규칙은 한 번에 한 곳에서만 실행되고 Alert도 하나만 만들어진다.

```sh
docker compose up -d --wait --scale worker=2
docker compose logs worker
```

- worker마다 동시에 3개까지 실행하고, 맡을 규칙이 없으면 1초마다 확인한다. 쿼리의 메모리 상한이 256MiB이므로 worker 하나가 ClickHouse 메모리를 최대 768MiB 쓴다.
- 다음 실행은 실행이 끝난 때부터 `schedule_seconds` 뒤다. 실행이 밀려 대기와 실행을 합친 시간이 30초를 넘으면 `window_seconds`의 여유가 줄어 이벤트를 놓칠 수 있다. 이때 `rule ran late`를 남긴다.
- 30초 안에 끝나는 규칙 수는 모든 규칙이 한꺼번에 밀렸을 때 worker마다 약 `3 × (29초 ÷ 규칙 하나의 실행 시간)`이다. 모두 제한 시간 9초를 다 써도 9개, 1초씩 걸리면 87개다. 더 많으면 worker를 늘린다. ClickHouse가 느려서 밀린 것이면 늘려도 소용없다.
- 고유 사용자 150만 개를 묶는 규칙은 개발 서버에서 혼자 돌면 약 1.6초, 3개를 동시에 돌리면 각각 약 4.7초(쿼리 메모리 126~135MiB)가 걸렸다. 평가의 제한은 6.5초이므로 이보다 큰 규칙은 동시에 돌 때 시간 초과될 수 있다.
- 규칙 하나가 실패해도 다른 규칙은 계속 실행한다. 실패한 규칙은 `schedule_seconds`와 60초 중 짧은 간격으로 다시 실행한다.
- worker가 실행 중에 죽으면 lease 20초가 끝난 뒤 다른 worker나 다시 뜬 worker가 규칙을 이어받는다. Compose는 오류로 끝난 worker를 다시 띄운다. 종료 신호를 받으면 평가를 취소하고 `canceled`로 기록한 뒤 5초 안에 끝난다.
- DB가 끊기면 계속 다시 접속한다. 재시작할 필요가 없다. 다만 중단이 길면 아래처럼 탐지에 빈 구간이 생긴다.
- 실행 이력은 끝난 지 7일이 지나면 지운다. 규칙마다 마지막 실행은 남긴다. worker마다 1분에 5,000행까지 지운다.

**탐지되지 않는 구간.** 평가는 언제나 최근 `window_seconds`만 본다. 규칙이 `window_seconds`보다 오래 평가에 성공하지 못하면 그 사이의 이벤트 일부는 저장돼 있어도 어느 평가에도 들어가지 않고, 돌아온 뒤에도 거슬러 평가하지 않는다. 이벤트는 남아 있으므로 그 기간을 [검색](#이벤트-검색)으로 확인한다.

| 경우 | 빠지는 이벤트 | 드러나는 로그 |
|---|---|---|
| PostgreSQL 중단 | 중단된 동안 저장된 이벤트 | `rule claim failed`, 돌아온 뒤 `rule ran late` |
| worker가 모두 멈춤 | 멈춘 동안 저장된 이벤트 | 다시 뜬 뒤 `rule ran late` |
| ClickHouse 중단 | 중단 직전에 저장된 이벤트 | `rule evaluation failed`뿐이다. 실패도 제때 실행된 것이라 `rule ran late`는 나오지 않는다 |
| 계속되는 평가 실패(시간 초과, 메모리 부족) | 실패하는 동안 저장된 이벤트 | 위와 같다 |

| 로그 | 뜻 |
|---|---|
| `rule claim failed`, `rule run cleanup failed` | PostgreSQL 오류. `cause`의 뜻은 [503이 계속될 때](#503이-계속될-때)와 같다. 돌아오면 `rule claim recovered`가 나온다 |
| `rule evaluation failed` | 평가 실패. `cause`가 실행 이력의 `error_code`와 같다 |
| `rule result not recorded` | 결과를 기록하지 못했다. `rule lease lost`면 실행하는 동안 규칙이 바뀌었거나 lease가 끝나 결과를 버렸다 |
| `rule matched too many groups` | 임계치를 넘은 그룹이 1,000개보다 많아 나머지를 뺐다 |
| `rule ran late` | 대기와 실행을 합쳐 30초를 넘었다 |
| `rule worker panicked` | 코드의 결함이다. `stack`에 위치가 있다. 평가나 기록이었으면 규칙은 실패로 남고 다음 간격에 다시 실행된다 |
| `rule queries are not finishing` | 제한 시간이 지난 쿼리 3개가 30초 넘게 끝나지 않아 새 규칙을 맡지 못한다 |

규칙, 메시지, `cause`가 같은 로그는 1분에 한 번만 남는다.

## Alert

브라우저에서는 `http://127.0.0.1:8080/#/alerts`에서 찾고, 제목을 누르면 상세가 열린다. 조건과 열어 둔 Alert는 주소에 남는다. 목록은 스스로 갱신하지 않으므로 "조회"를 다시 누른다.

- 상세에서 담당자를 적고 메모를 덧붙인다. 상태와 관계없이 할 수 있고 상태를 바꾸지 않는다. 담당자는 누구나 자유롭게 적는 이름이고 로그인한 계정과 연결되지 않는다. 메모에는 시각만 보이고 쓴 사람은 [감사 로그](#감사-로그)에만 남으며, 고치거나 지울 수 없다. 저장하지 않은 담당자는 상세를 닫으면 사라진다.
- 관련 이벤트 검색은 규칙의 검색식에 그룹을 더한 조건이다. Alert를 만든 뒤 규칙이 바뀌었거나 지워졌으면 탐지할 때의 검색식을 알 수 없어 그룹만으로 찾는다. 껐다 켜기만 한 것은 바뀐 것으로 보지 않는다.
- 서로 다른 값을 세는 규칙의 Alert는 설명(`summary`)이 "서로 다른 src_ip 4개 (임계치 3개)."로 시작한다. 근거는 최근 이벤트 100개라 그 값이 모두 들어 있지 않을 수 있다. 전체는 관련 이벤트 검색에 `| stats count by <필드>`를 붙여 본다.
- 그룹이 해시로 저장됐거나, 그룹이 없는데 규칙이 바뀌었으면 검색을 만들지 않는다. 근거 이벤트를 하나씩 연다.
- 근거 이벤트의 줄을 누르면 그 자리에서 펼친다(여러 줄을 함께 펼칠 수 있다). 필드는 상세 응답에 있는 것이고, 원본 JSON만 "원본 JSON 보기"를 눌렀을 때 `GET /api/v1/events/{id}`로 읽는다. 펼친 곳의 "앞뒤 5분의 모든 이벤트"는 조건 없이 그 이벤트의 앞뒤 5분을, "이 값만"은 값 하나로 앞뒤 30분을 Search에서 연다. 심각도는 이벤트의 것이라 Alert의 심각도와 다를 수 있다.
- 상세 맨 위의 줄(상태, 담당자, 근거 수, 메모 수)은 마지막으로 읽은 값이다. 근거 수는 `evidence_event_ids`의 수이고 이벤트 수가 더 많으면 함께 적는다.

아래는 화면이 쓰는 API다.

| 경로 | 기능 |
|---|---|
| `GET /api/v1/alerts` | 만든 시각의 최신순 목록 |
| `GET /api/v1/alerts/{id}` | Alert와 그룹, 메모, 근거 이벤트 |
| `PATCH /api/v1/alerts/{id}/status` | 상태 변경. 바뀐 Alert를 돌려준다 |
| `PATCH /api/v1/alerts/{id}/assignee` | 담당자 변경. 바뀐 Alert를 돌려준다 |
| `POST /api/v1/alerts/{id}/notes` | 메모 덧붙이기. 201과 저장한 메모 |

```sh
curl -b .minisiem-cookie 'http://127.0.0.1:8080/api/v1/alerts?status=open&severity=4&from=2026-12-24T00:00:00Z&page_size=50'
# {"items":[{"id":"...","rule_id":"...","rule_name":"반복 로그인 실패","severity":4,"status":"open","group_key":"src_ip=10.0.0.8",
#  "title":"반복 로그인 실패: src_ip=10.0.0.8","summary":"","first_seen":"...","last_seen":"...","event_count":5,
#  "evidence_event_ids":["..."],"assignee":"","created_at":"2026-12-24T01:01:00.123456Z","updated_at":"...",
#  "group_count":0,"confirmed_group_count":0}],"next_cursor":null}

curl -b .minisiem-cookie http://127.0.0.1:8080/api/v1/alerts/<id>
# {"id":"...",...,"groups":[],"notes":[{"body":"...","created_at":"..."}],"evidence":{"events":[{"id":"...",...}],"missing_event_ids":[],"error":null}}

curl -b .minisiem-cookie -X PATCH -H 'Content-Type: application/json' -d '{"status":"investigating"}' http://127.0.0.1:8080/api/v1/alerts/<id>/status
curl -b .minisiem-cookie -X PATCH -H 'Content-Type: application/json' -d '{"assignee":"김하나"}' http://127.0.0.1:8080/api/v1/alerts/<id>/assignee
curl -b .minisiem-cookie -H 'Content-Type: application/json' -d '{"body":"정기 점검 중인 서버다."}' http://127.0.0.1:8080/api/v1/alerts/<id>/notes
```

목록의 조건은 모두 선택이고 함께 쓰면 모두 맞는 것만 나온다. 모르는 이름, 빈 값, 두 번 쓴 이름은 400이다.

| 조건 | 설명 |
|---|---|
| `status` | `open`, `investigating`, `closed` |
| `severity` | 1~5. 같은 값만 찾는다 |
| `rule_id` | 규칙의 UUID. 지워진 규칙도 된다 |
| `group` | 그룹. `src_ip=203.0.113.5`, `username=alice`, `host="ws 13"`처럼 검색식의 조건 하나를 쓴다. 값이 비면 안 되고, 조건 전체가 4,096바이트까지라 그보다 긴 값의 그룹은 찾지 못한다. 보통 Alert와 그 그룹이 든 [그룹을 모은 Alert](#규칙당-alert-하나)를 함께 찾는다. 해시로 저장된 값도 원래 값으로 찾는다. 저장된 모양으로 바꾼 값이 응답의 `group`에 있다 |
| `from`, `to` | Alert를 만든 시각(`created_at`). RFC 3339. `from`은 포함하고 `to`는 포함하지 않으며, 마이크로초 아래는 버린다 |
| `page_size` | 1~200, 기본 100 |
| `cursor` | 앞 응답의 `next_cursor`. 나머지 조건은 처음 요청과 같아야 한다. `page_size`는 바꿔도 된다 |

- `next_cursor`는 다음 페이지가 있을 때만 있고 없으면 `null`이다.
- 상태는 `open`에서 `investigating`과 `closed`로, `investigating`에서 `closed`로, `closed`에서 `investigating`으로 바꿀 수 있다. 같은 상태로 바꾸는 것도 거부한다.
- `group_count`가 1 이상인 Alert의 상태를 바꿀 때는 화면에서 본 `group_count`를 함께 보낸다. 서버는 그 수를 `confirmed_group_count`로 남기고 줄이지 않는다. 닫으려는데 그사이 그룹이 더해졌으면 닫지 않고 409로 지금의 Alert와 더해진 그룹을 돌려준다. `investigating`에서 `investigating`으로도 바꿀 수 있고, 확인한 수만 바뀐다. 보통 Alert에 `group_count`를 보내면 400이다.
- `groups`는 최근에 더해진 순서의 모든 그룹이고, 앞에서 `group_count - confirmed_group_count`개가 확인한 뒤에 더해진 것이다. 그룹마다 `group_key`, `first_seen`, `last_seen`, `event_count`, `distinct_count`(서로 다른 값을 세는 규칙이 아니면 0), `added_at`이 있다. 이런 Alert의 `group_key`는 규칙의 `group_by`이고, `event_count`는 그룹마다 마지막으로 센 수의 합이라 전체 이벤트 수가 아니다. 근거는 마지막으로 바뀐 평가의 것을 그룹마다 하나씩 돌아가며 100개까지 고른다.
- `assignee`는 200바이트까지이고 앞뒤 공백은 지운다. 빈 문자열이면 담당자를 비운다. 두 사람이 동시에 바꾸면 나중 것이 남는다.
- 메모의 `body`는 1~4,096바이트이고 쓴 그대로 저장한다. `notes`는 오래된 것부터 모두 나오고 목록 응답에는 없다. Alert마다 100개까지이고, 동시에 덧붙이면 그 요청 수만큼 조금 넘을 수 있다. 응답을 받지 못한 요청을 다시 보내면 같은 메모가 두 번 남을 수 있으니 먼저 다시 읽는다.
- `updated_at`은 평가, 상태 변경, 담당자 변경 때 바뀐다. 메모를 덧붙일 때는 바뀌지 않는다. 억제 구간의 갱신은 담당자와 메모를 건드리지 않는다.
- 억제 구간에서 갱신된 Alert는 `first_seen`이 처음 값으로 남고 `event_count`, `summary`, 근거는 더하지 않고 마지막 평가의 것으로 바뀐다. 다만 `last_seen`이 늦어지지 않고 건수만 줄었으면 `updated_at`까지 그대로 둔다. 이때는 서로 다른 값의 수가 늘었어도 `summary`에 이전 수가 남는다. 발생 시각이 이른 이벤트가 늦게 수집되거나 규칙을 고치면 `first_seen`보다 이른 근거가 있을 수 있다.
- 새 이벤트가 적게 이어지면 앞선 이벤트가 평가 구간에서 빠져 `event_count`가 줄 수 있다. 반대로 `last_seen`보다 이른 이벤트가 늦게 수집되면, 건수가 줄어든 평가에서는 근거에 들어가지 않을 수 있다. 원본은 검색으로 찾을 수 있다.
- `evidence.events`는 `raw`가 없는 이벤트의 최신순 목록이다. 두 번 저장된 이벤트는 먼저 수집된 것 하나만 나온다.
- `evidence.missing_event_ids`는 찾지 못한 근거다. 보관 기간이 지나 지워진 이벤트다.
- 근거를 읽지 못해도 Alert는 200으로 온다. 이때 `evidence.error`에 `code`와 `message`가 있고 `events`와 `missing_event_ids`는 `null`이다.

| `evidence.error.code` | 뜻 |
|---|---|
| `too_many_requests` | 검색과 함께 쓰는 동시 실행 상한에 걸렸다. 잠시 뒤 다시 읽는다 |
| `evidence_timeout` | 요청을 받은 뒤 9초 안에 끝나지 않았다 |
| `evidence_too_large` | 근거를 모두 합쳐 32MiB, JSON으로 40MiB를 넘는다. 일부만 주지 않는다. `evidence_event_ids`를 `GET /api/v1/events/{id}`로 하나씩 읽는다 |
| `evidence_memory_limit` | 쿼리의 상한 256MiB를 넘었거나 DB의 메모리가 부족하다 |
| `evidence_failed` | ClickHouse 오류이거나 저장된 값을 JSON으로 만들지 못했다 |

| 상태 | `code` | 뜻 |
|---|---|---|
| 400 | `invalid_filter`, `invalid_status`, `invalid_assignee`, `invalid_note` | `details.errors`에 필드마다 `field`와 `message`가 있다. 조건의 이름을 알 수 없으면 `field`가 없다 |
| 400 | `invalid_group_count` | 그룹을 모은 Alert인데 `group_count`가 없거나 지금의 수보다 크다 |
| 400 | `invalid_cursor`, `invalid_request`, `invalid_id` | 다른 조건의 커서다. 정해진 필드만 있는 JSON 객체가 아니다. id가 UUID가 아니다 |
| 404 | `alert_not_found` | 그 id의 Alert가 없다 |
| 409 | `invalid_transition` | 지금 상태에서 바꿀 수 없다. 다른 곳에서 먼저 바꿨을 수도 있으니 다시 읽는다 |
| 409 | `groups_changed` | 본 뒤에 그룹이 더해져 닫지 않았다. `details.alert`가 지금의 Alert, `details.groups`가 더해진 그룹이다. 확인하고 `details.alert.group_count`로 다시 보낸다 |
| 409 | `alert_note_limit` | 메모가 이미 100개다 |
| 503 | `alert_store_failed` | PostgreSQL이 2초 안에 처리하지 못했다. 바꾸는 요청이었다면 반영됐는지 확인한다 |

원인은 API 로그의 `alert request failed`, `alert evidence failed`에서 `cause`로 확인한다.

## 대시보드

브라우저에서 `http://127.0.0.1:8080/`을 열면 Overview가 나온다. 구간은 주소에 남고 기본은 최근 24시간이다. 이벤트의 건수, 막대, 분포의 값을 누르면 같은 구간과 조건의 [검색](#이벤트-검색)으로, Alert의 건수와 목록을 누르면 Alerts 화면으로 간다.

막대그래프(Overview와 Search)의 막대는 UTC의 눈금에 맞춰져 있어 양 끝의 막대가 조회 범위를 벗어난다. 서버는 범위 안의 이벤트만 세므로, 그런 막대는 빗금으로 그리고 가리켰을 때의 글에는 실제로 센 구간과 "부분 구간(30분 중 19분 54초)"를 적는다. 아래의 눈금은 막대의 경계가 아니라 브라우저 시각의 자리에 놓이고, 최대인 막대 위에는 세모가, 왼쪽에는 최대와 그 절반의 값이 있다.

- 화면과 상단은 30초마다 요청 하나로 함께 갱신한다. 탭이 보이지 않으면 멈추고 돌아오면 바로 갱신한다.
- 상단의 수집 상태는 마지막 수집이 5분 이내면 "정상", 넘으면 "멈춤"이다. 서버의 시각끼리 비교하므로 브라우저의 시계와 관계없다. 이벤트가 드물게 들어오는 환경에서는 장애가 아니어도 "멈춤"이 될 수 있다.
- 멈춘 동안에는 모든 화면의 머리글 아래에 띠가 보이고, Overview의 "최근 15분"과 규칙의 미리보기·실행 결과에도 수가 실제보다 적을 수 있다고 표시한다. 저장된 이벤트가 아예 없으면 띠가 없다.
- 갱신하지 못하면 이전 값을 두고 언제의 값인지 표시한다. 띠도 마지막으로 읽은 값이 멈춤이면 내리지 않는다. 한 번도 읽지 못한 값은 0이 아니라 "확인 못 함"이다.
- "최근 15분"을 눌러 여는 검색은 서버가 그 수를 센 구간을 그대로 쓴다. 그 뒤에 수집된 이벤트가 있으면 검색의 건수가 더 많을 수 있다.

아래는 화면이 쓰는 API다.

`GET /api/v1/dashboard/summary`는 Overview 화면의 값을 한 번에 돌려준다. `from`과 `to`(RFC 3339, 최대 30일)는 필수이고 다른 조건은 400이다. 아래 날짜는 이벤트가 있는 기간으로 바꾼다. 그대로 보내면 0건일 수 있다.

```sh
curl -b .minisiem-cookie 'http://127.0.0.1:8080/api/v1/dashboard/summary?from=2026-12-24T00:00:00Z&to=2026-12-24T01:00:00Z'
# {"from":"2026-12-24T00:00:00Z","to":"2026-12-24T01:00:00Z",
#  "events":{"total":120,"histogram":{"interval_seconds":60,"buckets":[{"start":"2026-12-24T00:00:00Z","count":2},...]},
#   "severity":[{"value":3,"count":90},...],"source_type":[...],"src_ip":[{"value":null,"count":70},{"value":"10.0.0.8","count":5},...],
#   "username":[{"value":"","count":70},...],"last_15m":31,"last_15m_from":"2026-12-24T00:45:20.123Z","last_15m_to":"2026-12-24T01:00:20.123Z",
#   "last_ingested_at":"2026-12-24T01:00:12.345Z","error":null},
#  "alerts":{"open":3,"severity":[{"value":4,"count":3}],"recent":[{"id":"...",...}],"investigating_new_groups":0,"error":null}}
```

- 집계가 분 단위이므로 `from`은 분으로 내리고 `to`는 분으로 올린다. 응답의 `from`, `to`가 실제로 쓴 구간이다.
- `total`은 `histogram`의 합, `severity`의 합과 같다. 히스토그램은 빈 구간도 포함해 최대 121개이고 간격은 1분 이상이다. UTC 눈금에 맞추므로 첫 구간이 `from`보다 앞서 시작할 수 있다.
- 분포는 상위 10개다. 값이 없는 이벤트도 한 값으로 세며, `src_ip`는 `null`, `username`은 빈 문자열이다. `src_ip`와 `username`은 원본에서 하나씩 따로 구하므로 그사이 저장된 이벤트가 더 들어갈 수 있다.
- 보관 기간(30일)보다 오래된 구간은 분 단위 집계와 원본이 지워지는 시점이 달라 `total`이 원본이나 검색의 건수와 다를 수 있다.
- `events`에서 이벤트를 직접 지워도 분 단위 집계에는 남는다. `events_per_minute`도 함께 정리해야 `total`이 맞는다.
- `last_15m`은 요청한 구간과 관계없이 발생 시각이 최근 15분인 이벤트 수다. 분에 맞추지 않는다. `last_15m_from`(포함)과 `last_15m_to`(포함하지 않음)가 실제로 센 구간이고, 검색의 `from`, `to`에 그대로 넣으면 같은 이벤트를 센다.
- `last_ingested_at`은 발생 시각과 관계없이 마지막에 저장된 이벤트의 수집 시각이다. 보관 중인 이벤트가 없으면 `null`이다. 동시에 저장된 요청이 있으면 실제보다 그 요청들의 간격만큼 이를 수 있다. `system.parts`를 읽어 구하므로, ClickHouse 계정을 따로 만들어 권한을 줄이면 이 테이블의 `SELECT` 권한을 줘야 한다. 없으면 `events` 전체가 `search_failed`다.
- `alerts`는 요청한 구간과 관계없는 현재 상태다. `open`과 `severity`는 `open`인 Alert만 세고, `recent`는 모든 상태에서 만든 시각이 늦은 10개다. `investigating_new_groups`는 상태를 바꾼 사람이 본 뒤에 그룹이 더해진 `investigating` Alert의 수다.
- 이벤트와 Alert는 저장소가 달라 한쪽을 읽지 못해도 200으로 온다. 읽지 못한 쪽에는 `error`(`code`, `message`)만 있고 나머지 필드가 없다. 둘 다 읽지 못해도 200이다.

| `error.code` | 뜻 |
|---|---|
| `too_many_requests` | `events`. 검색과 함께 쓰는 동시 실행 상한에 걸렸다 |
| `search_timeout`, `search_memory_limit`, `search_failed` | `events`. [검색](#이벤트-검색)의 같은 코드와 뜻이 같다 |
| `alert_store_failed` | `alerts`. PostgreSQL에서 읽지 못했다(2초 초과 포함) |

요청이 잘못되면 400이고 `code`는 `invalid_time`, `invalid_time_range`, `invalid_request`다. 원인은 API 로그의 `dashboard events failed`, `dashboard alerts failed`에서 `cause`로 확인한다.

## 운영 지표

```sh
curl http://127.0.0.1:8080/metrics          # Prometheus 텍스트 형식 0.0.4
curl http://127.0.0.1:8080/api/v1/health
# {"status":"ok","components":{"api":"ok","clickhouse":"ok","postgres":"ok"},
#  "summary":{"window_seconds":300,"ingest_failures":0,"slow_searches":0,"rule_runs":60,"rule_failures":0,"rule_delay_seconds":0.4}}
```

| 지표 | 종류 | 뜻 |
|---|---|---|
| `minisiem_ingest_requests_total{result}` | counter | 수집 요청 수. `result`는 [응답의 `code`](#재시도)이고 성공은 `ok`다 |
| `minisiem_ingest_events_total{result}` | counter | 이벤트 수. `stored`, `duplicate`, `rejected`(검증 실패), `unconfirmed`(저장이 확인되지 않음. 실제로는 저장됐을 수 있다) |
| `minisiem_search_requests_total{result}` | counter | `/events/search` 요청 수. `result`는 [응답의 `code`](#이벤트-검색)이고 성공은 `ok`다 |
| `minisiem_search_duration_seconds` | histogram | 검색이 자리를 기다리고 ClickHouse에서 실행된 시간. 실패, 시간 초과, 취소도 넣고 실행하지 않은 400과 429는 뺀다 |
| `minisiem_slots_in_use{slot}`, `minisiem_slots_max{slot}` | gauge | 동시 실행 자리의 사용량과 한도. `store`(저장), `search`(검색, 상세 조회, 규칙 평가, 근거 조회, 대시보드의 쿼리), `response`(그 응답) |
| `minisiem_slot_rejections_total{slot}` | counter | 자리가 없어 처리하지 않은 횟수. 수집 본문을 읽는 자리(`/events` 32개, `/events/bulk` 8개)의 거부는 여기에 없고 `minisiem_ingest_requests_total{result="too_many_requests"}`로만 보인다 |
| `minisiem_db_pool_connections_in_use{db}`, `minisiem_db_pool_connections_max{db}` | gauge | API의 연결 풀 사용량과 한도. `clickhouse`, `postgres` |
| `minisiem_rule_stats_up` | gauge | PostgreSQL에서 규칙의 상태를 읽었으면 1, 못 읽었으면 0. 0이면 아래 세 지표가 없다 |
| `minisiem_rule_runs_last_5m{result}` | gauge | 최근 5분에 끝난 규칙 실행 수. 성공은 `ok`, 나머지는 실행 이력의 `error_code`이고 `clickhouse:번호`는 `clickhouse_error`로 합친다 |
| `minisiem_rules_overdue` | gauge | 예정 시각이 지났는데 끝나지 않은 활성 규칙 수. 실행 중인 규칙도 센다 |
| `minisiem_rule_max_delay_seconds` | gauge | 그중 가장 오래 지난 시간. 30초를 넘으면 worker가 밀렸거나 멈춘 것이다 |

- `result`의 `canceled`는 클라이언트가 응답 전에 끊은 요청, `panic`은 코드의 결함으로 응답하지 못한 요청이다. 저장소 호출에서 난 panic은 응답대로 `storage_failed`, `search_failed`다. 본문을 보내다 끊으면 `incomplete_body`다.
- 본문 전체를 거부한 요청(`malformed_request`, `too_many_events`, `body_too_large`)은 이벤트가 몇 건인지 알 수 없어 이벤트 수에 넣지 않는다. 429와, 저장할 자리를 기다리다 끝난 `storage_timeout`, `canceled`도 이벤트를 읽기 전이라 넣지 않는다.
- counter와 자리, 연결 풀은 API 프로세스 하나의 값이고 다시 시작하면 0부터 센다. `minisiem_rule`로 시작하는 지표는 PostgreSQL에서 읽어 모든 API가 같은 값을 주므로 더하지 않는다. 규칙을 지우면 실행 이력도 지워진다. worker의 연결 풀은 나오지 않는다.
- `summary`는 최근 5분의 값이다. `ingest_failures`는 요청은 맞지만 저장하지 못한 요청(`storage_*`, `panic`)이고 400과 429는 세지 않는다. `slow_searches`는 2초(필드 검색 p95 목표)보다 오래 걸린 검색이다. `rule_failures`는 `ok`와 `canceled`가 아닌 실행이다. `canceled`는 worker를 종료하거나 요청을 끊은 것이라 뺀다. 앞의 두 값은 1분 단위로 세어 실제 구간이 4~5분이다. 규칙의 세 값은 읽지 못하면 `null`이다.
- PostgreSQL을 기다리는 시간은 1초까지다. 못 읽은 원인은 API 로그의 `rule stats failed`에서 `cause`로 확인한다.

## 구조와 범위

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

### 핵심 범위

- JSON/NDJSON 이벤트 단건 및 일괄 수집
- 공통 이벤트 스키마로 정규화
- 시간 범위, 필드, 전문 검색
- 제한된 파이프형 검색 문법
- 임계치 기반 탐지 규칙과 Alert 생성
- Overview, Search, Alerts, Rules 화면
- 데모용 보안 로그 생성기

SPL 전체 호환, 에이전트 설치, 분산 메시지 브로커, 머신러닝 탐지, 멀티 테넌시 UI는 MVP 범위가 아니다. 데이터 모델에는 `tenant_id`를 포함해 이후 확장 경로를 남긴다.

### 추천 기술 스택

| 영역 | 선택 | 선택 이유 |
|---|---|---|
| Backend | Go 1.26.12, `net/http`, `log/slog` | 적은 런타임 의존성과 동시성, 단일 바이너리 배포 |
| Event store | ClickHouse 26.6, `clickhouse-go/v2` | 대량 이벤트 적재, 컬럼 집계, 네이티브 text index |
| Metadata store | PostgreSQL 18.4, `pgx/v5` | 규칙, Alert 상태, 저장 검색 등 트랜잭션 데이터 |
| Query DSL | `participle/v2` + 자체 AST/compiler | 문자열 치환 없이 검증된 ClickHouse SQL 생성 |
| Detection | 별도 Go worker 명령 | API와 독립적으로 규칙 평가 인스턴스 확장 |
| Frontend | jQuery 4.0.0, HTML, CSS | Node 빌드 없이 조사 기능 중심 화면 구현 |
| Static delivery | Go `embed` | HTML/CSS/JS를 API 바이너리에 포함 |
| Test | `go test`, QUnit, Playwright, k6 | 패키지, 브라우저 흐름, 대량 적재 검증 |
| Local runtime | Docker Compose | API, worker, ClickHouse, PostgreSQL을 재현 가능하게 관리 |

이벤트와 메타데이터를 처음부터 분리한다. ClickHouse에는 수정하지 않는 이벤트와 집계를 저장하고 PostgreSQL에는 상태 변경과 트랜잭션이 필요한 규칙, Alert, worker 실행 이력을 저장한다. 초기에는 브로커 없이 ClickHouse batch/async insert를 사용하고, 폭주 흡수나 재처리가 필요해질 때 `EventSink` 인터페이스 뒤에 Kafka 또는 Redpanda를 추가한다.

### 목표 성능

개발 PC와 1,000만 건의 데모 이벤트를 기준으로 측정한다.

- 지속 일괄 수집: 초당 5,000건 이상
- 일반 필드 검색: p95 2초 이하
- text index 토큰 검색: p95 3초 이하
- 대시보드 조회: p95 2초 이하
- 탐지 지연: 이벤트 수집 후 30초 이하
- 기본 보관 기간: 30일, ClickHouse TTL로 관리
- API 인스턴스가 2개 이상이어도 중복 Alert 방지

수치는 최소 8코어, RAM 16GB, SSD 개발 환경을 가정한 프로토타입 측정 목표이며 하드웨어와 이벤트 크기를 결과에 함께 기록한다. 재는 방법은 [성능 측정과 저장 상태 점검](docs/PERFORMANCE.md)에 있다.

## 문서

- [검색 문법](docs/SEARCH_SYNTAX.md)
- [API 문서(OpenAPI 3.1)](docs/openapi.json): 모든 경로, 요청과 응답의 형식, 오류 코드. 테스트가 실제 응답과 비교한다
- [프로젝트 상세 명세](docs/PROJECT_SPEC.md)
- [검색 쿼리의 실행 계획](docs/SEARCH_PLANS.md)
- [성능 측정과 저장 상태 점검](docs/PERFORMANCE.md): 1,000만 건 적재, k6 측정, part와 merge 확인
