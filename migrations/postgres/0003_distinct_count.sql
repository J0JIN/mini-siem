-- 비어 있으면 이벤트 수를, 있으면 이 필드의 서로 다른 값의 수를 threshold와 비교한다.
ALTER TABLE rules ADD COLUMN distinct_field text NOT NULL DEFAULT '' CHECK (octet_length(distinct_field) <= 200);

-- 0002가 넣은 두 번째 규칙을 명세 7.3대로 고친다. 넣은 뒤 한 번이라도 고치거나 켠 규칙은 updated_at이 바뀌어 남긴다.
-- 실행 중이던 평가는 이전 내용의 결과이므로 규칙을 고칠 때처럼 lease를 없앤다.
-- 처음 설치할 때는 0002와 같은 트랜잭션이라 now()가 created_at보다 앞선다.
UPDATE rules SET distinct_field = 'src_ip', description = '10분 동안 같은 계정이 서로 다른 출발지 IP 3개 이상에서 쓰였다.',
    next_run_at = now(), updated_at = greatest(now(), created_at), lease_token = NULL, lease_expires_at = NULL
WHERE name = '여러 IP에서 같은 계정 사용 (예제)' AND NOT enabled AND updated_at = created_at
    AND description = '10분 동안 같은 계정이 서로 다른 출발지 IP 3개 이상에서 쓰였는지 찾으려는 규칙이다. '
        '지금은 서로 다른 IP의 수를 셀 수 없어 정확히 표현할 수 없다. 켜면 IP와 관계없이 계정의 인증 이벤트가 3건 이상일 때 탐지한다.'
    AND query = 'category=authentication src_ip!=""' AND window_seconds = 600 AND threshold = 3 AND group_by = 'username'
    AND severity = 3 AND cooldown_seconds = 600 AND schedule_seconds = 15;
