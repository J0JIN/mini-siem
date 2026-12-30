package metastore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// maxJoinGroups에 이른 묶음 Alert에는 그룹을 더하지 않고 새로 만든다. 평가마다 한 번만 확인하므로, 한 평가가 1,000개까지
// 더하는 지금은 Alert 하나의 그룹이 1,999개를 넘지 않는다.
const maxJoinGroups = 1000

// AlertGroup은 묶음 Alert(single_alert인 규칙이 만든 Alert)에 든 그룹 하나다.
type AlertGroup struct {
	GroupKey      string    `json:"group_key"`
	FirstSeen     time.Time `json:"first_seen"`
	LastSeen      time.Time `json:"last_seen"`
	EventCount    int64     `json:"event_count"`
	DistinctCount int64     `json:"distinct_count"` // 서로 다른 값을 세는 규칙이 아니면 0이다.
	AddedAt       time.Time `json:"added_at"`
}

// GroupsChangedError는 닫으려는 사람이 본 뒤에 그룹이 더해져 닫지 않았다는 뜻이다. 둘은 같은 순간의 값이다.
type GroupsChangedError struct {
	Alert  Alert
	Groups []AlertGroup // 본 뒤에 더해진 것. 최근에 더해진 순
}

func (e *GroupsChangedError) Error() string { return "alert groups changed" }

// ListAlertGroups는 Alert에 처음 더해진 그룹 limit개를 최근에 더해진 순으로 반환한다. limit에 읽어 둔 Alert의 GroupCount를 넣으면
// 그사이 그룹이 더해졌어도 그 Alert의 수와 맞는다.
func (s *Store) ListAlertGroups(ctx context.Context, id string, limit int32) ([]AlertGroup, error) {
	groups, err := readGroups(ctx, s.pool, id, 0, limit)
	if err != nil {
		return nil, fmt.Errorf("list alert groups: %w", safeError(ctx, err))
	}
	return groups, nil
}

// readGroups는 더해진 순서로 skip개 다음의 limit개를 최근에 더해진 순으로 읽는다. 한 평가가 더한 그룹은 added_at이 같아 이름순이다.
func readGroups(ctx context.Context, db querier, id string, skip, limit int32) ([]AlertGroup, error) {
	rows, _ := db.Query(ctx, `
		SELECT * FROM (
			SELECT group_key, first_seen, last_seen, event_count, distinct_count, added_at FROM alert_groups
			WHERE alert_id = $1 ORDER BY added_at, group_key DESC OFFSET $2 LIMIT $3) picked
		ORDER BY added_at DESC, group_key`, parseID(id), skip, limit)
	return pgx.CollectRows(rows, pgx.RowToStructByName[AlertGroup])
}

// CountNewGroupAlerts는 확인한 뒤에 그룹이 더해진 investigating Alert를 센다.
func (s *Store) CountNewGroupAlerts(ctx context.Context) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM alerts
		WHERE status = $1 AND confirmed_group_count > 0 AND group_count > confirmed_group_count`, StatusInvestigating).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count new group alerts: %w", safeError(ctx, err))
	}
	return n, nil
}

// recordGroups는 그룹마다 위에서부터 처음 맞는 것을 한다.
//  1. 억제 중이고 그 Alert가 닫히지 않았으면 거기에 있는 값을 갱신한다.
//  2. 억제 중이고 그 Alert가 closed면 아무것도 하지 않는다.
//  3. 같은 group_by의 최신 묶음 Alert가 닫히지 않았고, 만든 지 cooldown이 지나지 않았고, 자리가 있으면 거기에 더한다.
//  4. 나머지는 모두 새 Alert 하나에 넣는다.
//
// 억제 중이란 더해진 지 cooldown이 지나지 않은 것이다. 예전 Alert에서 억제 중인 그룹이 있으면 한 평가가 Alert 여럿을 바꾼다.
//
// 잠그는 순서는 rules 행, 그 규칙의 alerts 행(id순), alert_groups다. rules 행은 호출하는 쪽이 이미 잠갔으므로 같은 규칙의 기록은
// 하나씩 하고, Alert의 상태 말고는 여기서 읽은 것이 바뀌지 않는다. 상태와 담당자 변경은 alerts 행 하나만, 규칙의 수정과 삭제는
// alerts를 건드리지 않고 rules 행만 잠그므로 서로 엇갈려 기다리지 않는다. 메모는 alerts 행의 KEY SHARE만 얻어 기다리지도 않는다.
func (s *Store) recordGroups(ctx context.Context, tx pgx.Tx, rule Rule, detections []Detection) error {
	if len(detections) == 0 {
		return nil
	}
	ruleID := parseID(rule.ID)
	keys := make([]string, len(detections))
	for i, d := range detections {
		keys[i] = d.GroupKey
	}
	rows, _ := tx.Query(ctx, `
		SELECT DISTINCT ON (group_key) group_key, alert_id FROM alert_groups
		WHERE rule_id = $1 AND group_key = ANY($2) AND added_at + $3 * interval '1 second' > `+s.clock+`
		ORDER BY group_key, added_at DESC, alert_id`, ruleID, keys, rule.CooldownSeconds)
	suppressed := map[string]pgtype.UUID{} // 억제 중인 그룹과 그 Alert
	lock := []pgtype.UUID{}
	var key string
	var id pgtype.UUID
	if _, err := pgx.ForEachRow(rows, []any{&key, &id}, func() error {
		suppressed[key] = id
		lock = append(lock, id)
		return nil
	}); err != nil {
		return err
	}

	var latest pgtype.UUID
	var episode int32
	var joinable bool
	err := tx.QueryRow(ctx, `
		SELECT id, episode, created_at + $3 * interval '1 second' > `+s.clock+` AND group_count < $4 FROM alerts
		WHERE rule_id = $1 AND group_key = $2 ORDER BY episode DESC LIMIT 1`,
		ruleID, rule.GroupBy, rule.CooldownSeconds, maxJoinGroups).Scan(&latest, &episode, &joinable)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if joinable {
		lock = append(lock, latest)
	}

	// 닫는 중인 트랜잭션이 있으면 기다린 뒤의 상태를 읽는다. 여기서 잠근 뒤에는 이 기록이 끝나야 닫을 수 있다.
	rows, _ = tx.Query(ctx, "SELECT id, status <> $2 FROM alerts WHERE id = ANY($1) ORDER BY id FOR NO KEY UPDATE", lock, StatusClosed)
	active := map[pgtype.UUID]bool{}
	var open bool
	if _, err := pgx.ForEachRow(rows, []any{&id, &open}, func() error { active[id] = open; return nil }); err != nil {
		return err
	}

	var created pgtype.UUID
	members := map[pgtype.UUID][]Detection{} // Alert마다 이번 평가에서 걸린 그룹
	var targets []pgtype.UUID                // members의 열쇠
	for _, d := range detections {
		target, ok := suppressed[d.GroupKey]
		switch {
		case ok && !active[target]:
			continue
		case ok:
		case joinable && active[latest]:
			target = latest
		default:
			if !created.Valid {
				// 그룹이 여럿일 때의 값은 saveGroups가 채운다. 그룹이 하나면 제목은 이대로 남는다.
				if err := tx.QueryRow(ctx, `
					INSERT INTO alerts (rule_id, rule_name, severity, group_key, episode, title, summary,
						first_seen, last_seen, event_count, evidence_event_ids, created_at, updated_at, group_count)
					VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, '{}', `+s.clock+`, `+s.clock+`, 1) RETURNING id`,
					ruleID, rule.Name, rule.Severity, rule.GroupBy, episode+1, d.Title, rule.Description,
					d.FirstSeen, d.LastSeen, d.EventCount).Scan(&created); err != nil {
					return err
				}
			}
			target = created
		}
		if members[target] == nil {
			targets = append(targets, target)
		}
		members[target] = append(members[target], d)
	}
	for _, target := range targets {
		if err := s.saveGroups(ctx, tx, rule, target, members[target]); err != nil {
			return err
		}
	}
	return nil
}

// saveGroups는 잠근 묶음 Alert 하나에 이번 평가의 그룹을 더하거나 갱신하고, Alert의 값을 모든 그룹에 맞춘다.
// 그룹을 갱신하는 조건은 recordDetections가 Alert를 갱신하는 조건과 같다. 바뀐 그룹이 없으면 Alert도 그대로 둔다.
func (s *Store) saveGroups(ctx context.Context, tx pgx.Tx, rule Rule, alertID pgtype.UUID, detections []Detection) error {
	var keys []string
	var first, last []time.Time
	var events, distinct []int64
	for _, d := range detections {
		keys, first, last = append(keys, d.GroupKey), append(first, d.FirstSeen), append(last, d.LastSeen)
		events, distinct = append(events, d.EventCount), append(distinct, d.DistinctCount)
	}
	// 화면은 앞에서부터 센 수로 새 그룹을 가리므로, DB의 시계가 뒤로 가도 앞의 평가가 더한 그룹보다 늦은 시각이어야 한다.
	// Alert를 만든 시각보다도 이르지 않아야 Alert가 그룹을 받는 동안 그 안의 그룹이 모두 억제 중이다.
	saved, err := tx.Exec(ctx, `
		INSERT INTO alert_groups (alert_id, rule_id, group_key, first_seen, last_seen, event_count, distinct_count, added_at)
		SELECT $1::uuid, $2::uuid, d.*, (
			SELECT greatest(`+s.clock+`, created_at, (SELECT max(added_at) + interval '1 microsecond' FROM alert_groups WHERE alert_id = $1))
			FROM alerts WHERE id = $1)
		FROM unnest($3::text[], $4::timestamptz[], $5::timestamptz[], $6::bigint[], $7::bigint[]) d
		ON CONFLICT (alert_id, group_key) DO UPDATE SET
			last_seen = greatest(alert_groups.last_seen, excluded.last_seen),
			event_count = excluded.event_count,
			distinct_count = excluded.distinct_count
		WHERE excluded.last_seen > alert_groups.last_seen OR excluded.event_count >= alert_groups.event_count`,
		alertID, parseID(rule.ID), keys, first, last, events, distinct)
	if err != nil || saved.RowsAffected() == 0 {
		return err
	}
	_, err = tx.Exec(ctx, `
		UPDATE alerts SET group_count = g.n, first_seen = g.first_seen, last_seen = g.last_seen, event_count = g.events,
			title = CASE WHEN g.n = 1 THEN title ELSE rule_name || ': ' || group_key || ' ' || g.n || '개' END,
			summary = $2, evidence_event_ids = $3, updated_at = `+s.clock+`
		FROM (SELECT count(*) AS n, min(first_seen) AS first_seen, max(last_seen) AS last_seen, sum(event_count)::bigint AS events
			FROM alert_groups WHERE alert_id = $1) g
		WHERE id = $1`, alertID, rule.Description, mixEvidence(detections))
	return err
}

// mixEvidence는 그룹마다 최근 것부터 하나씩 돌아가며 maxEvidence개까지 고른다.
func mixEvidence(detections []Detection) []pgtype.UUID {
	picked := []pgtype.UUID{}
	for i := range maxEvidence { // 그룹 하나의 근거도 maxEvidence개까지다.
		for _, d := range detections {
			if i < len(d.EvidenceEventIDs) && len(picked) < maxEvidence {
				picked = append(picked, parseID(d.EvidenceEventIDs[i]))
			}
		}
	}
	return picked
}
