# OCSF 전환 설계

- 상태: **초안. 사용자 확인 전이며 구현하지 않았다.**
- 작성일: 2026-12-30
- 기준: [OCSF](https://schema.ocsf.io/) 1.10.0

## 1. 요약

수집 API가 받는 이벤트를 OCSF 하나로 통일한다. 원본 로그를 OCSF로 바꾸는 일은 API 밖의 어댑터가 맡는다. DB의 검색용 열과 검색식은 그대로 둔다.

```mermaid
flowchart LR
    A[auth.log] --> C[collector 어댑터]
    B[Windows 보안 로그] --> C
    D[ECS] --> C
    T[일반 텍스트] --> C
    O[OCSF NDJSON] -->|변환 없음| C
    S[Syslog] --> Y[syslog 어댑터]
    C -->|OCSF| V["수집 API v2<br/>검증, 열로 옮기기"]
    Y -->|OCSF| V
    X[OCSF를 보내는 프로그램] -->|OCSF| V
    V --> H[(ClickHouse)]
    H --> Q[검색, 탐지, 화면]
```

| 바뀌는 것 | 그대로인 것 |
|---|---|
| 수집 API가 받는 형식 | DB의 기존 열과 정렬 키 |
| collector, syslog, generator가 보내는 형식 | `src_ip=...` 같은 검색식 |
| `attributes` 안의 이름 | 기본 규칙 4개와 판정 결과 |
| 이벤트 상세의 원문(OCSF가 된다) | 계정, 토큰, Alert, 감사 로그 |

## 2. 목표와 범위

목표

1. 새 로그 종류는 어댑터만 추가해 받는다. API, DB, 검색, 탐지는 고치지 않는다.
2. OCSF를 내보내는 제품의 이벤트를 변환 없이 받는다.
3. 전환 전후에 같은 로그의 탐지 결과가 같다.

하지 않는 것

- DB 열과 검색어를 OCSF 이름으로 바꾸기
- OCSF 스키마 전체를 API에서 검사하기
- 플러그인 방식의 어댑터 실행 환경. 지금은 Go 함수로 충분하다.
- 방화벽, 웹 서버, 클라우드 어댑터. 실제 로그로 시험한 뒤 필요한 것만 만든다.

## 3. 수집 API

### 새 주소를 쓴다

| 주소 | 형식 |
|---|---|
| `POST /api/v2/events`, `POST /api/v2/events/bulk` | OCSF만 |
| `POST /api/v1/events`, `POST /api/v1/events/bulk` | 지금 형식. 마지막 단계에서 없앤다 |

토큰, 크기와 건수 한도, `Idempotency-Key`, 응답 형식은 v1과 같다. 검색 등 나머지 API는 v1에 그대로 있다.

같은 주소에서 형식만 바꾸면 **버전이 어긋났을 때 로그를 잃는다.** 새 collector가 옛 API에 OCSF를 보내면 이벤트가 모두 거부되고, collector는 거부된 줄을 건너뛴다. 주소가 다르면 404가 되어 collector는 위치를 남기고 멈추고, syslog는 쌓아 두고 기다린다.

### 검증

저장할 수 없거나 뜻을 알 수 없는 것만 거부한다.

| 항목 | 거부하는 경우 |
|---|---|
| `metadata.version` | 없거나 1.x가 아님 |
| `metadata.product` | `name`과 `uid`가 모두 없음 |
| `class_uid`, `category_uid`, `activity_id`, `type_uid` | 없거나 정수가 아님. `type_uid`가 `class_uid × 100 + activity_id`가 아님 |
| `severity_id` | 없거나 0~6, 99가 아님 |
| `time` | 없거나 밀리초 정수가 아님. 30일보다 오래됐거나 24시간 넘게 앞섬 |
| 이벤트 전체 | 256KiB나 중첩 32단계를 넘음. ClickHouse가 저장하지 못하는 JSON(지금의 `attributes` 검사와 같음) |

**클래스마다 다른 필수 항목은 거부하지 않는다.** 예를 들어 OCSF의 로그인 이벤트에는 `user`가 필수지만, PAM 로그에는 사용자를 알 수 없는 로그인 실패가 있다. 이를 거부하면 탐지에서 빠진다. 어댑터는 모르는 값을 지어내지 않고 비워 둔다. 그래서 이런 이벤트는 OCSF 검증기를 통과하지 못한다.

IP가 아닌 `src_endpoint.ip`처럼 열에 넣을 수 없는 값도 거부하지 않는다. 열은 비우고 값은 `attributes`에 남긴다. 1,024바이트를 넘는 값은 열에만 잘라 넣고 원래 값을 `attributes`에 남긴다.

### 버전

어댑터는 1.10.0으로 보내고 API는 1.x를 모두 받는다. OCSF는 1.0.0 뒤로 주 버전이 같으면 이전 버전과 호환된다는 관례를 따른다. 모르는 속성은 `attributes`에 남으므로 새 부 버전 때문에 API를 고칠 일은 드물다. 2.x는 따로 검토한다.

## 4. 저장

기존 열은 OCSF에서 뽑은 검색용 값이 된다. API가 채우며 보내는 쪽은 열을 직접 정할 수 없다.

### 열 대응표

왼쪽부터 처음으로 값이 있는 것을 쓴다.

| 열 | OCSF |
|---|---|
| `id` | `metadata.uid`가 UUID일 때만. 아니면 지금처럼 `Idempotency-Key`와 원문으로 만든다 |
| `tenant_id`, `ingested_at` | 서버가 정한다. `metadata.tenant_uid`는 믿지 않는다 |
| `timestamp` | `time` |
| `source_type` | `class_uid`로 정한다(아래) |
| `source` | `metadata.source`, `metadata.product.name`, `metadata.product.uid` |
| `host` | `device.hostname`, `device.name`, `dst_endpoint.hostname`(로그인만) |
| `severity` | `severity_id` 1~5는 그대로, 6은 5, 0과 99는 1 |
| `category`, `action` | 클래스와 결과로 정한다(아래) |
| `message` | `message`, `raw_data`의 앞 16KiB, 클래스와 활동 번호 |
| `src_ip`, `dst_ip` | `src_endpoint.ip`, `dst_endpoint.ip` |
| `username` | `user.name`, `actor.user.name` |
| `process_name` | `process.name`, `actor.process.name`, `service.name`(로그인만), `actor.application.name` |
| `event_code` | `metadata.event_code` |
| `tags` | `metadata.labels` |
| `class_uid` (새 열) | `class_uid` |
| `attributes` | 열로 그대로 옮긴 값과 `raw_data`를 뺀 나머지 전부. OCSF 이름 그대로 |
| `raw` | 받은 OCSF 이벤트 전체 |

원본 로그 한 줄은 `raw` 안의 `raw_data`에 있다. `message`와 같으면 넣지 않는다.

심각도 이름은 지금 화면의 1~5(정보, 낮음, 보통, 높음, 치명)와 OCSF의 1~5가 같다. 0, 6, 99는 원래 값을 `attributes.severity_id`에 남긴다.

### `source_type`과 `category`

| `class_uid` | `source_type` | `category` |
|---|---|---|
| 3002 Authentication | `auth` | `authentication` |
| 그 밖의 3xxx (계정과 권한) | `auth` | `iam` |
| 1007 Process Activity | `endpoint` | `process` |
| 그 밖의 1xxx (시스템) | `endpoint` | `system` |
| 2xxx (탐지 결과) | `finding` | `malware` 배열이 있으면 `malware`, 없으면 `finding` |
| 4xxx (네트워크) | `network` | `network` |
| 5xxx, 6xxx, 7xxx, 8xxx | `discovery`, `application`, `remediation`, `unmanned` | `source_type`과 같음 |
| 0 Base Event | `application` | 비움 |

확장 클래스(예: 201003)는 100,000으로 나눈 나머지로 같은 표를 쓴다. 1xxx, 4xxx 등에도 `malware` 배열이 있으면 `category`는 `malware`다. 로그인만 예외다.

### `action`

탐지 결과를 정하는 표다. 해당하지 않으면 비운다.

| 대상 | 조건 | `action` |
|---|---|---|
| 3002 | `activity_id`가 1(Logon)이나 7(Account Switch)이고 `status_id`가 1 / 2 | `success` / `failure` |
| 1007 | `activity_id`가 1(Launch) | `started` |
| 3002가 아닌 것 | `disposition_id`가 2(Blocked)나 6(Dropped) / 1(Allowed) | `blocked` / `allowed` |
| 3002가 아닌 것 | `disposition_id`가 없거나 0이고 `action_id`가 2(Denied) / 1(Allowed) | `blocked` / `allowed` |

- 로그오프, Kerberos 티켓, 사전 인증(3002의 2~6)은 결과가 있어도 세지 않는다. 시도 하나가 4625와 4771로 함께 남아 두 번 세는 것을 막는 지금의 기준과 같다.
- 보안 제품이 무차별 대입을 탐지한 결과(2xxx)는 로그인 실패로 세지 않는다.

### DB 변경

```sql
ALTER TABLE events ADD COLUMN IF NOT EXISTS class_uid UInt32 DEFAULT 0;
```

- 열 하나만 더한다. 기존 행을 다시 쓰지 않는다. 집계 테이블과 정렬 키는 그대로다.
- `class_uid=3002`로 검색할 수 있게 한다. 활동과 결과는 `attributes.activity_id`, `attributes.status_id`로 찾는다.
- **기존 이벤트는 변환하지 않는다.** 30일이 지나면 지워진다. 전환 전의 이벤트는 `class_uid`가 0이고 `attributes.metadata.version`이 없다.

## 5. 어댑터

어댑터는 원본 한 줄을 받아 OCSF 이벤트를 만드는 함수다. 지금의 collector와 syslog 안에 있는 해석기를 그대로 쓰고 결과를 만드는 부분만 바꾼다. 공통 구조체와 만드는 함수는 `internal/ocsf`에 둔다.

모든 어댑터의 약속

1. **버리지 않는다.** 해석하지 못한 줄은 Base Event(`class_uid` 0)로 보낸다.
2. **지어내지 않는다.** 모르는 값은 비우고, 정해진 번호를 모르면 0(Unknown)을 쓴다.
3. **원문을 남긴다.** 해석한 줄은 원래 줄을 `raw_data`에 넣는다. 너무 커서 뺄 때는 지금처럼 경고를 남긴다.
4. **같은 입력에는 같은 결과를 낸다.** 다시 보내도 중복되지 않게 하는 조건이다.
5. 대응할 OCSF 속성이 없는 값은 `unmapped`에 넣는다.

### 원본별 대응

| 원본 | OCSF |
|---|---|
| sshd와 PAM의 로그인 | 3002, Logon. 결과는 `status_id`, 프로그램은 `service.name` |
| su, sudo | 3002, Account Switch, `account_switch_type_id` 1. 대상 계정은 `user`, 실행한 계정은 `actor.user` |
| Windows 4624, 4625 | 3002, Logon, `status_id` 1, 2 |
| Windows 4634, 4647 | 3002, Logoff |
| Windows 4648 | 3002, Logon, `status_id` 0. 결과는 4624나 4625에 있다 |
| Windows 4768 / 4771 | 3002, Authentication Ticket / Preauth, Kerberos |
| Windows 4776 | 3002, Other(`activity_name`은 `Credential Validation`), NTLM |
| Windows 4740 | 3007 User Management, Lock |
| ECS의 로그인 | 3002. 지금의 ECS 판정표에서 성공과 실패로 보는 것만 Logon에 결과를 넣는다 |
| ECS의 악성코드 | 2004 Detection Finding과 `malware` |
| 그 밖의 ECS | `network`는 4001, 나머지는 Base Event. 원래 ECS 필드는 `unmapped`에 둔다 |
| 일반 텍스트, 로그인이 아닌 Syslog | Base Event. Syslog의 프로그램은 `actor.application.name` |
| OCSF NDJSON (`-format ocsf`) | 그대로 보낸다. JSON 객체가 아닌 줄만 Base Event로 보낸다 |

로그인 실패 하나의 예다. OCSF 공식 검증기에서 오류와 경고가 없었다.

```json
{
  "class_uid": 3002, "category_uid": 3, "activity_id": 1, "type_uid": 300201,
  "time": 1798592401000, "severity_id": 3, "status_id": 2,
  "message": "Failed password for invalid user admin from 192.0.2.10 port 50000 ssh2",
  "metadata": {"version": "1.10.0", "profiles": ["host"], "log_format": "syslog", "source": "web-1",
               "product": {"name": "MiniSIEM collector", "vendor_name": "MiniSIEM"}},
  "user": {"name": "admin"}, "src_endpoint": {"ip": "192.0.2.10"},
  "service": {"name": "sshd"}, "device": {"hostname": "bastion-01", "type_id": 0},
  "raw_data": "Dec 30 10:00:01 bastion-01 sshd[1201]: Failed password for invalid user admin from 192.0.2.10 port 50000 ssh2",
  "unmapped": {"auth_method": "password", "invalid_user": "true"}
}
```

저장된 뒤에는 `source_type=auth category=authentication action=failure src_ip=192.0.2.10 username=admin host=bastion-01 process_name=sshd severity=3`으로 찾는다. 지금과 같다.

## 6. 사용자에게 달라지는 것

`attributes`의 이름이 바뀐다. 이 이름을 쓰는 **저장된 검색과 사용자 규칙은 직접 고쳐야 한다.** 기본 규칙은 쓰지 않는다.

| 지금 | 전환 뒤 |
|---|---|
| `attributes.src_host` | `attributes.src_endpoint.hostname` |
| `attributes.workstation` | `attributes.src_endpoint.name` |
| `attributes.domain` | `attributes.user.domain` |
| `attributes.logon_type` | `attributes.logon_type_id` |
| `attributes.status`, `attributes.sub_status` | `attributes.status_code`, `attributes.unmapped.sub_status` |
| `attributes.ruser` | `attributes.actor.user.name` |
| `attributes.auth_method`, `attributes.invalid_user` | `attributes.unmapped.auth_method`, `attributes.unmapped.invalid_user` |
| `attributes.syslog.*` | `attributes.unmapped.syslog.*` |
| ECS의 `attributes.event.type` 등 | `attributes.unmapped.event.type` 등 |

그 밖에 달라지는 것

- 4740(계정 잠금)의 `category`가 `authentication`에서 `iam`으로 바뀐다.
- ECS 이벤트 중 로그인, 악성코드, 네트워크가 아닌 것은 `category`가 빈다. `attributes.unmapped.event.category`로 찾는다.
- collector의 `-source-type`이 없어진다. 클래스로 정하기 때문이다. `-source`는 그대로다.
- v1으로 직접 보내던 프로그램은 OCSF로 바꾸거나 collector를 거쳐야 한다.

자동으로 바꾸지 않는 이유는 전환 뒤 30일 동안 옛 이름과 새 이름의 이벤트가 함께 있기 때문이다. 전환할 때 옛 이름을 쓰는 규칙과 저장된 검색의 목록을 찾는 명령을 문서에 넣는다.

## 7. 진행 순서와 되돌리기

| 단계 | 내용 | 되돌리기 |
|---|---|---|
| 1 | `internal/ocsf`, v2 API, `class_uid` 열. v1은 그대로 | API를 이전 버전으로 바꾼다. 더한 열은 두어도 된다 |
| 2 | collector와 syslog가 v2로 보냄. `-format ocsf` 추가 | 어댑터를 이전 버전으로 바꾼다. v1이 있어 그대로 동작한다 |
| 3 | generator, 성능 측정, 브라우저 테스트, README를 v2로 | revert |
| 4 | v1 수집 제거 | revert. 저장된 이벤트에는 영향이 없다 |
| 5 | 실제 로그로 시험 | - |

각 단계는 PR 하나다. 4단계는 3단계까지 문제가 없음을 확인한 뒤 한다.

**API를 먼저, 어댑터를 나중에 올린다.** 되돌릴 때는 반대다. 순서가 틀려도 404로 멈추고 로그를 잃지 않는다.

collector가 보내다 만 묶음은 형식이 바뀌면 다른 이벤트가 되어 중복될 수 있다. 새 collector는 옛 형식으로 보내다 만 묶음이 상태 파일에 있으면 시작하지 않고, 이전 버전으로 마저 보내라고 알린다.

## 8. 완료 조건

1. **탐지 결과가 같다.** 지금의 인증 로그, Syslog, ECS 테스트 입력을 모두 새 경로로 보내 열의 값을 비교한다. 6절에 적은 것만 다르다.
2. 기본 규칙 4개가 같은 입력에서 같은 수의 Alert를 만든다.
3. 클래스마다 예시 하나가 OCSF 공식 검증기를 통과한다. 검증기는 외부 서비스라 합성 예시만 손으로 확인하고, CI에서는 쓰지 않는다.
4. 옛 API와 새 어댑터, 새 API와 옛 어댑터를 붙여도 이벤트를 잃지 않는다.
5. 보내다 만 묶음이 있는 상태 파일로 새 collector가 시작하지 않는다.
6. 수집 5,000건/초와 검색 목표를 다시 재서 통과한다.
7. 독립 리뷰, 다른 모델의 교차 리뷰, 실제 서버 QA를 거친다. 탐지에 영향을 주는 변경이다.

## 9. 위험과 제한

| 위험 | 대응 |
|---|---|
| 이벤트가 커져 저장 공간과 수집 속도가 나빠짐 | 1단계에서 전후의 크기와 속도를 잰다. 목표에 못 미치면 `attributes`에서 `metadata`의 고정 값을 뺀다 |
| 여러 건을 묶은 OCSF 이벤트(`count`가 2 이상)를 한 건으로 셈 | 첫 버전의 제한으로 문서에 적는다. `attributes.count`로 찾을 수 있다. 지금의 어댑터는 지금처럼 나누어 보내므로 영향이 없다 |
| 같은 로그인을 원본 로그와 보안 제품이 함께 보내 두 번 셈 | 지금도 있는 제한이다. 한쪽만 보내도록 안내한다 |
| 제품마다 OCSF를 다르게 채움 | 실제 로그로 확인한 제품만 지원한다고 적는다 |
| 원문에 개인정보나 비밀이 있음 | 지금과 같다. 가리지 않으며 로그인한 모든 사용자가 본다 |

## 10. 확인이 필요한 결정

| | 결정 | 제안 |
|---|---|---|
| 1 | 지금 형식의 v1 수집을 없앨지 | 4단계에서 없앤다 |
| 2 | 클래스별 필수 항목이 빠진 이벤트 | 받는다. 거부하면 로그인 실패를 놓친다 |
| 3 | `attributes`의 이름이 바뀌는 것 | 받아들인다. 고칠 목록을 찾는 방법을 제공한다 |
| 4 | DB 변경 | `class_uid` 열 하나만 더한다 |

## 참고

- [OCSF 1.10.0 Authentication](https://schema.ocsf.io/1.10.0/classes/authentication), [Base Event](https://schema.ocsf.io/1.10.0/classes/base_event), [Metadata](https://schema.ocsf.io/1.10.0/objects/metadata)
- [Understanding OCSF](https://github.com/ocsf/ocsf-docs/blob/main/overview/understanding-ocsf.md)
