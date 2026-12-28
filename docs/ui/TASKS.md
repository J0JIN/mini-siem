# UI 개선 로드맵과 작업

기능은 그대로 두고 화면을 SOC 분석가가 매일 쓸 수 있는 수준으로 다듬는다. 제품 계약은 [PROJECT_SPEC.md](../PROJECT_SPEC.md), 결정과 이유는 [DECISIONS.md](DECISIONS.md)에 있다.

## 로드맵

| 단계 | 내용 | 다음 단계로 가는 조건 |
|---|---|---|
| 1. 분석 | UX 진단, 프론트엔드 구조 분석, 기준선 검증 | 세 결과를 비교해 충돌을 정리 |
| 2. 시안 | 디자인 기준, 공통 틀과 Overview 시안 | 사용자가 시안을 확인 |
| 3. 공통 틀과 Overview | 색·글자·간격 기준, 머리글과 탐색, Overview | 디자인 검수와 QA 통과 |
| 4. 조사 화면 | Search, Alerts | 디자인 검수와 QA 통과 |
| 5. 나머지 | Rules, 로그인 | 디자인 검수와 QA 통과 |

## 모든 작업의 공통 조건

- 담당: 디자인은 시안과 기준, 개발은 제품 코드와 자동 테스트, QA는 독립 검증, 마스터는 배정·결정·병합을 맡는다.
- 변경 금지: API, DB, 검색 문법, 기능 제거, 새 패키지, 외부 글꼴과 CDN.
- 완료: 확인된 시안대로 구현, 디자인 검수, 회귀 테스트와 필수 시나리오 통과, 미해결 Critical·High 0건, Middle·Low 처리 방향 결정, 1280·1920·375px와 두 테마 확인, CI 통과, 남은 한계 기록.
- CI 통과와 사람이 보는 사용성 확인은 따로 기록한다.

상태: `BACKLOG` `DESIGN` `READY` `IN_PROGRESS` `DESIGN_REVIEW` `QA_REVIEW` `REWORK` `BLOCKED` `DONE`

## 작업

| ID | 목적 | 담당 | 대상과 범위 | 선행 | 검증 | 상태 |
|---|---|---|---|---|---|---|
| UI-GLOBAL-001 | UX 진단, 디자인 기준, 첫 시안 | 디자인 | 전체 화면 진단, 공통 틀과 Overview 시안 | - | 사용자 확인 | DONE |
| UI-GLOBAL-002 | 안전하게 바꿀 구조와 순서 파악 | 개발 | `web/`, `webtest/` 분석. 코드 변경 없음 | - | 마스터 검토 | DONE |
| UI-GLOBAL-003 | 변경 전 기준선 기록 | QA | 전체 화면의 현재 동작과 필수 시나리오 | - | 서버 없는 기준선 완료. 실제 화면 확인은 화면별 작업의 QA에서 한다 | DONE |
| UI-GLOBAL-004 | 공통 틀에 디자인 기준 적용 | 개발 | 색·글자·간격 변수, 머리글, 탐색, 공통 요소 | 001 확인, 002 | 공통 틀 시나리오, QA-001(강제 색상에서 현재 메뉴 표시)과 QA-002(고정 머리글이 focus를 가림) 수정, `qunit.html`을 `index.html`과 맞춤 | DONE |
| UI-OVERVIEW-001 | 중요한 수치와 Alert가 먼저 보이게 함 | 개발 | Overview | UI-GLOBAL-004 | Overview 시나리오 | DONE |
| UI-OVERVIEW-002 | "최근 15분"의 수와 그 링크로 연 Search의 건수가 구간 시작 1초 안의 이벤트만큼 다름(QA C-10, Low) | 개발 | Overview의 링크 구간. 디자인 변경 전부터 있던 동작 | - | 회귀 테스트 | BACKLOG |
| UI-SEARCH-001 | 목록을 보며 연달아 조사 | 디자인 → 개발 | Search와 이벤트 상세 | UI-OVERVIEW-001 | Search 시나리오 | DONE |
| UI-SEARCH-002 | 폭이 좁거나 열이 많으면 message 열이 표 안의 가로 스크롤 뒤로 밀림(QA C-11, Low). 옆 상세를 연 채 action, username, host가 길면 1600px에서 160px, 1700px에서 60px, 1920px에서 36px이 표 안에서 넘침(PR #48의 측정). 보통 값에서는 넘치지 않음 | 디자인 | Search의 기본 열과 좁은 화면의 표 | UI-SEARCH-001 | 결정 뒤 정함 | BACKLOG |
| UI-SEARCH-003 | 상세를 연 채 폭이 1279→1280px, 1599↔1600px을 넘으면 연 줄 위의 긴 IPv6 줄만큼 연 줄이 움직임. 화면 안에는 남음(QA C-12, Low) | 개발 | Search의 자리 맞추기 | UI-SEARCH-001 | 회귀 테스트 | BACKLOG |
| UI-ALERTS-001 | Alert 분류와 처리 동선 단축 | 디자인 → 개발 | Alerts와 상세 | UI-SEARCH-001 | Alerts 시나리오. PR 세 개: 모양과 순서(#50, 병합), 쓰던 글 보호(진행 중), 옆 상세 | IN_PROGRESS |
| UI-RULES-001 | 규칙 상태와 편집 폼 가독성 | 디자인 → 개발 | Rules | UI-GLOBAL-004 | Rules 시나리오 | READY |
| UI-GLOBAL-005 | 로그인 화면에 같은 기준 적용 | 디자인 → 개발 | 로그인 | UI-GLOBAL-004 | 로그인 시나리오 | READY |
| UI-ALERTS-002 | 규칙을 껐다 켜기만 해도 기존 Alert의 관련 검색이 검색식을 잃음(QA C-9, Low) | 개발 | Alert 상세의 관련 검색. 디자인 변경 전부터 있던 동작 | - | 회귀 테스트 | BACKLOG |
| UI-GLOBAL-006 | 담당자 201바이트, 메모 4,097바이트나 빈 메모처럼 받을 수 없는 값의 안내 끝에 영어가 붙음(QA C-14, Low) | 개발 | 400 응답의 필드 오류 문구. 디자인 변경 전부터 있던 동작 | - | 회귀 테스트 | BACKLOG |

관련 Issue와 PR은 생기면 해당 작업 줄에 적는다.
