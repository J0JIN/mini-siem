# 검색 문법

Search 화면의 검색창, `POST /api/v1/events/search`의 `query`, 탐지 규칙의 `query`에 쓰는 문법이다. SPL과 비슷하지만 호환되지 않는다. 기간은 검색식이 아니라 화면이나 요청의 `from`, `to`로 정한다.

`search`로 표시한 예시는 [빠른 시작](../README.md#빠른-시작)의 데모 이벤트에서 결과가 나온다. 테스트가 이 문서의 예시를 모두 실행한다.

## 조건

조건은 공백으로 잇는다. 모두 맞는 이벤트를 찾으며, `AND`를 써도 뜻이 같다. 조건이 없으면 기간 안의 모든 이벤트다.

```search
source_type=auth severity>=3 "failed password"
category=authentication AND action=failure
```

하나라도 맞는 이벤트는 `OR`로, 맞지 않는 이벤트는 `NOT`으로 찾는다. 괄호로 묶을 수 있다.

```search
action=failure OR action=blocked
NOT action=failure
category=authentication (action=failure OR "accepted password") NOT src_ip=10.20.0.1
```

- `NOT`, `AND`(공백 포함), `OR` 순으로 먼저 묶인다. `a OR b c`는 `a OR (b c)`이고, `NOT a b`는 `(NOT a) b`다.
- `NOT`은 조건에 맞는 이벤트를 뺀 나머지를 모두 찾는다. `NOT src_ip=10.20.0.1`에는 IP가 없는 이벤트도 나온다.
- `AND`, `OR`, `NOT`은 소문자로 써도 같다. 그래서 `file not found`는 `file`이 있고 `found`가 없는 메시지를 찾는다. 문구는 `"file not found"`로 쓴다.
- 조건과 조건, 조건과 바깥 괄호 사이는 띄어 쓴다. `failed(ssh)`나 `(a)(b)`는 오류다.
- 단어나 문구를 `OR`나 `NOT` 안에 쓰면 인덱스를 쓰지 못해 기간 안의 메시지를 모두 읽는다. 이벤트가 많으면 검색이나 규칙 평가가 시간 초과로 실패할 수 있다. 기간을 좁히거나 바깥에 다른 단어 조건을 함께 쓰면 빨라진다.

| 연산자 | 쓰는 필드 |
|---|---|
| `=`, `!=` | 모든 필드 |
| `>`, `>=`, `<`, `<=` | `severity`, `timestamp`, `ingested_at` |

| 필드 | 값 |
|---|---|
| `source_type`, `source`, `host`, `category`, `action`, `username`, `process_name`, `event_code`, `message` | 문자열. 전체가 같아야 하고 대소문자를 구분한다 |
| `severity` | 1~5 |
| `src_ip`, `dst_ip` | IPv4 또는 IPv6 주소 하나. `10.0.0.0/8` 같은 대역은 쓸 수 없다 |
| `timestamp`, `ingested_at` | RFC 3339 시각. 밀리초까지 쓸 수 있다 |
| `tags` | 태그 하나. 그 태그가 있는 이벤트를 찾는다 |
| `id` | UUID |
| `attributes.<경로>` | 정규화하지 않은 값. 문자열로 비교한다. 중첩된 값은 `attributes.http.status`처럼 점으로 잇는다 |

```search
source_type=network action=blocked
src_ip!=10.20.0.1 tags=external
timestamp>=2026-01-01T09:00:00+09:00
attributes.dst_port=443
```

- 값에 공백이나 `,`, `(`, `|` 같은 기호가 있으면 큰따옴표로 감싼다. 안에 든 `"`는 `\"`로, `\`는 `\\`로 쓴다.
- 빈 값 `""`은 값이 없다는 뜻이다. 항상 값이 있는 `severity`, `timestamp`, `ingested_at`, `id`에는 쓸 수 없다. `!=`는 값이 없는 이벤트도 찾으므로, 값이 있는 것만 찾으려면 `!=""`를 더한다.

```search
attributes.file_path="C:\\Temp\\sample.exe"
username=""
username!=user0001 username!=""
```

`attributes`에는 검색할 수 없는 값이 있다. 이런 값은 이벤트 상세의 원문에서 확인한다.

- 경로의 이름에는 글자, 숫자, `_`, `-`, `@`만 쓸 수 있다. 공백이나 `/` 같은 다른 기호가 든 키는 찾을 수 없다.
- `{"http":{"status":200}}`에서 `attributes.http`처럼 객체를 가리키는 경로는 값이 없는 것으로 본다. `attributes.http.status`까지 쓴다.

## 메시지 검색

필드 없이 쓴 단어와 큰따옴표로 감싼 문구는 `message`에서 찾는다. 영문은 대소문자를 구분하지 않는다.

```search
malware
"Failed Password for"
```

- 단어 전체가 같아야 한다. `fail`로는 `failed`를 찾지 못한다. 단어는 영문자와 숫자가 이어진 부분이고, 한글 같은 다른 문자도 단어의 일부다. 그래서 `로그인`으로 `로그인이`를 찾지 못한다.
- 단어를 여러 개 쓰면 순서와 관계없이 모두 있는 메시지를, 문구로 쓰면 그대로 이어진 메시지를 찾는다.
- 단어로 된 `AND`, `OR`, `NOT`을 찾으려면 `"or"`처럼 큰따옴표로 감싼다.

## 명령

조건 뒤에 `|`로 잇는다. `stats`, `sort`, `limit` 순서로 한 번씩만 쓴다. 탐지 규칙에는 쓸 수 없다.

| 명령 | 결과 |
|---|---|
| `stats count` | 이벤트 수 하나. 뒤에 다른 명령을 쓸 수 없다 |
| `stats count by <필드>` | 값마다 센 이벤트 수. 건수가 많은 순이다. `limit`이 없으면 요청의 `page_size`(기본 100)까지만 나온다. `message`, `tags`, `id`, 시각으로는 묶을 수 없다 |
| `stats dc(<필드>)` | 그 필드의 서로 다른 값의 수 하나. 뒤에 다른 명령을 쓸 수 없다 |
| `stats dc(<필드>) by <필드>` | 묶은 값마다 센 서로 다른 값의 수. 많은 순이다. 쓸 수 있는 필드와 나오는 개수는 `stats count by`와 같다 |
| `sort <필드> asc`, `sort <필드> desc` | 정렬. `stats count` 뒤에서는 `count`, `stats dc()` 뒤에서는 `dc`나 묶은 필드만, 목록에서는 `message`, `tags`, `id`, `attributes`가 아닌 필드만 쓴다. 없으면 최신순이다 |
| `limit <수>` | 앞에서부터 1~1,000개 |

```search
severity>=3 | stats count
category=authentication | stats count by src_ip
action=failure | stats count by username | sort count desc | limit 10
| stats count by attributes.dst_port | sort count asc
| stats dc(src_ip)
category=authentication | stats dc(src_ip) by username | sort dc desc | limit 10
severity>=4 | sort timestamp desc | limit 50
| sort severity desc
```

`sort`와 `limit`은 결과의 목록에만 적용된다. 전체 건수와 히스토그램은 `stats dc()`에서도 조건에 맞는 이벤트를 모두 센다.

`stats dc()`는 근삿값이 아니라 정확한 수를 센다.

- 두 값이 같은지는 `=`와 같은 기준으로 본다. 대소문자가 다르면 다른 값이고, IPv4 주소와 `::ffff:`를 붙인 같은 주소는 한 값이며, `attributes`의 수 `443`과 문자열 `"443"`도 한 값이다.
- 값이 없는 이벤트는 세지 않는다. 그룹의 이벤트에 모두 값이 없으면 0이다. 두 번 저장된 이벤트의 값은 한 번만 센다.
- 서로 다른 값이 아주 많아 쿼리의 메모리 상한을 넘으면 틀린 수 대신 `search_memory_limit` 오류가 된다. 기간을 좁히거나 조건을 더한다.
- `dc()`의 괄호는 조건을 묶는 괄호가 아니다. `stats` 뒤에서만 쓰고 필드 하나만 넣는다.

## 쓸 수 없는 것

아래 식은 모두 `invalid_query` 오류이고, 응답의 `details`에 `position`(1부터 세는 문자 위치)과 `reason`이 있다.

```search-error
action=failure OR
username= OR host=a
(severity>=4
()
action=(failure OR blocked)
user*
src_ip=10.20.0.0/16
unknown=1
id=""
severity=""
attributes.my/key=1
severity>=6
host>a
message='failed password'
| limit 1001
| limit 10 | sort severity desc
| stats count by message
| stats dc(message)
| stats dc(src_ip, host)
| stats dc(src_ip) by username | sort count desc
| eval x=1
```

검색식은 4,096바이트, 조건 50개, 괄호 32겹까지다.
