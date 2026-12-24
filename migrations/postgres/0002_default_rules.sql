-- 명세 7.3의 기본 규칙. 이 파일은 한 번만 적용되므로 사용자가 고치거나 지운 규칙을 되살리지 않는다.
-- 만든 시각을 1마이크로초씩 달리해 목록에서 아래 순서로 나오게 한다.
INSERT INTO rules (name, description, enabled, query, window_seconds, threshold, group_by, severity,
    cooldown_seconds, schedule_seconds, next_run_at, created_at, updated_at)
SELECT name, description, enabled, query, window_seconds, threshold, group_by, severity, 600, 15, at, at, at
FROM (VALUES
    (1, '반복 로그인 실패', '5분 동안 같은 출발지 IP에서 로그인 실패가 5회 이상 발생했다.', true,
        'category=authentication action=failure', 300, 5, 'src_ip', 4),
    (2, '여러 IP에서 같은 계정 사용 (예제)', '10분 동안 같은 계정이 서로 다른 출발지 IP 3개 이상에서 쓰였는지 찾으려는 규칙이다. '
        '지금은 서로 다른 IP의 수를 셀 수 없어 정확히 표현할 수 없다. 켜면 IP와 관계없이 계정의 인증 이벤트가 3건 이상일 때 탐지한다.', false,
        'category=authentication src_ip!=""', 600, 3, 'username', 3),
    (3, '치명 이벤트', '심각도 5인 이벤트가 발생했다.', true,
        'severity=5', 300, 1, '', 5),
    (4, '같은 호스트의 반복 악성코드 차단', '5분 동안 같은 호스트에서 악성코드 차단이 3회 이상 발생했다.', true,
        'category=malware action=blocked', 300, 3, 'host', 4)
) AS defaults (position, name, description, enabled, query, window_seconds, threshold, group_by, severity),
    LATERAL (SELECT now() + position * interval '1 microsecond' AS at) AS created;
