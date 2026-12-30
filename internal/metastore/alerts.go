package metastore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// Alert의 상태다.
const (
	StatusOpen          = "open"
	StatusInvestigating = "investigating"
	StatusClosed        = "closed"
)

// previousStatuses는 각 상태로 바꿀 수 있는 현재 상태다.
var previousStatuses = map[string][]string{
	StatusOpen:          {},
	StatusInvestigating: {StatusOpen, StatusClosed},
	StatusClosed:        {StatusOpen, StatusInvestigating},
}

const (
	maxEvidence  = 100
	maxAlertPage = 1000
)

// MaxAlertNotes는 Alert 하나의 메모 수다. 메모는 상세 응답에 모두 들어가므로 합쳐 400KiB를 넘지 않게 한다.
const MaxAlertNotes = 100

// Detection은 평가에서 임계치를 넘은 그룹 하나다.
//
// GroupKey, Title, Summary에 로그의 값을 넣을 때는 호출하는 쪽이 NUL과 길이를 처리해야 한다.
// 하나라도 저장할 수 없으면 CompleteRule이 그 실행의 결과 전체를 거부한다.
type Detection struct {
	GroupKey         string // 그룹을 나누지 않으면 비워 둔다.
	Title            string
	Summary          string
	FirstSeen        time.Time
	LastSeen         time.Time
	EventCount       int64
	DistinctCount    int64    // 서로 다른 값을 세는 규칙에서만 있다. 보통 Alert에는 Summary로만 남는다.
	EvidenceEventIDs []string // 최근 이벤트의 UUID
}

func (d Detection) validate(v *validator) {
	v.text("group_key", d.GroupKey, 0, 2048)
	v.text("title", d.Title, 1, 4096)
	v.text("summary", d.Summary, 0, 4096)
	v.check(!d.FirstSeen.After(d.LastSeen), "last_seen", "must not be before first_seen")
	v.check(d.EventCount > 0, "event_count", "must be positive")
	v.check(len(d.EvidenceEventIDs) <= maxEvidence, "evidence_event_ids", "exceeds %d items", maxEvidence)
	for _, id := range d.EvidenceEventIDs {
		if !parseID(id).Valid {
			v.check(false, "evidence_event_ids", "each id must be a UUID")
			break
		}
	}
}

// recordDetections는 억제 구간 안의 Alert가 있으면 갱신하고, 없으면 새로 만든다. 구간은 Alert를 만든 시각부터
// 규칙의 현재 cooldown이 지나기 전까지다. 구간 안의 Alert가 closed면 아무것도 하지 않는다.
//
// last_seen이 늦어지지 않고 건수만 줄었으면 새 이벤트 없이 오래된 이벤트가 평가 구간에서 빠진 것으로 보고 Alert를 그대로 둔다.
//
// 동시에 실행돼 같은 구간을 새로 만들려 하면 고유 제약에 걸린 쪽이 먼저 만든 Alert를 갱신한다.
func (s *Store) recordDetections(ctx context.Context, tx pgx.Tx, rule Rule, detections []Detection) error {
	batch := &pgx.Batch{}
	for _, d := range detections {
		evidence := make([]pgtype.UUID, len(d.EvidenceEventIDs))
		for i, id := range d.EvidenceEventIDs {
			evidence[i] = parseID(id)
		}
		batch.Queue(`
			INSERT INTO alerts (rule_id, rule_name, severity, group_key, episode, title, summary,
				first_seen, last_seen, event_count, evidence_event_ids, created_at, updated_at)
			VALUES (@rule_id, @rule_name, @severity, @group_key,
				coalesce((
					SELECT CASE WHEN created_at + @cooldown * interval '1 second' > `+s.clock+` THEN episode ELSE episode + 1 END
					FROM alerts WHERE rule_id = @rule_id AND group_key = @group_key
					ORDER BY episode DESC LIMIT 1), 1),
				@title, @summary, @first_seen, @last_seen, @event_count, @evidence, `+s.clock+`, `+s.clock+`)
			ON CONFLICT (rule_id, group_key, episode) DO UPDATE SET
				-- 규칙을 고친 뒤에는 이전보다 이른 이벤트만 잡힐 수 있다.
				last_seen = greatest(alerts.last_seen, excluded.last_seen),
				event_count = excluded.event_count,
				summary = excluded.summary, -- 서로 다른 값의 수가 들어 있을 수 있어 event_count와 함께 바꾼다.
				evidence_event_ids = excluded.evidence_event_ids,
				updated_at = excluded.updated_at
			WHERE alerts.status <> 'closed'
				AND (excluded.last_seen > alerts.last_seen OR excluded.event_count >= alerts.event_count)`,
			pgx.NamedArgs{
				"rule_id": parseID(rule.ID), "rule_name": rule.Name, "severity": rule.Severity, "cooldown": rule.CooldownSeconds,
				"group_key": d.GroupKey, "title": d.Title, "summary": d.Summary, "first_seen": d.FirstSeen, "last_seen": d.LastSeen,
				"event_count": d.EventCount, "evidence": evidence,
			})
	}
	return tx.SendBatch(ctx, batch).Close()
}

// Alert는 저장된 Alert다.
type Alert struct {
	ID               string
	RuleID           string // 규칙이 지워졌을 수 있다.
	RuleName         string // Alert를 만들 때의 이름
	Severity         int16
	Status           string
	GroupKey         string
	Title            string
	Summary          string
	FirstSeen        time.Time
	LastSeen         time.Time
	EventCount       int64
	EvidenceEventIDs []string
	Assignee         string // 비어 있으면 담당자가 없다. 사용자가 적은 이름이고 본인인지는 확인하지 않는다.
	CreatedAt        time.Time
	UpdatedAt        time.Time // 평가, 상태, 담당자가 바꾼 시각. 메모는 바꾸지 않는다.
	// GroupCount는 묶음 Alert에 든 그룹의 수이고 보통 Alert에서는 0이다. 묶음 Alert의 GroupKey는 규칙의 GroupBy이고,
	// EventCount는 그룹마다 마지막으로 센 수의 합이다.
	GroupCount          int32
	ConfirmedGroupCount int32 // 상태를 바꾼 사람이 본 그룹의 수. 줄지 않는다. 그 뒤에 더해진 것이 새 그룹이다.
}

const alertColumns = `id, rule_id, rule_name, severity, status, group_key, title, summary,
	first_seen, last_seen, event_count, evidence_event_ids, assignee, created_at, updated_at, group_count, confirmed_group_count`

// AlertFilter에서 값이 없는 조건은 적용하지 않는다.
type AlertFilter struct {
	Status   string
	Severity int16
	RuleID   string
	GroupKey string       // 저장된 그룹의 값. 보통 Alert의 것과 묶음 Alert에 든 것을 함께 찾는다.
	From, To *time.Time   // 만든 시각의 범위. From은 포함하고 To는 포함하지 않는다.
	Before   *AlertCursor // 이 Alert보다 오래된 것만 읽는다.
	Limit    int          // 1~1,000
}

// AlertCursor는 목록에서의 위치다. 앞 페이지의 마지막 Alert에서 만든다.
type AlertCursor struct {
	CreatedAt time.Time
	ID        string
}

// ListAlerts는 만든 시각의 최신순으로 Alert를 반환한다. last_seen은 읽는 동안에도 바뀌어 정렬에 쓰지 않는다.
func (s *Store) ListAlerts(ctx context.Context, f AlertFilter) ([]Alert, error) {
	var v validator
	_, known := previousStatuses[f.Status]
	v.check(f.Status == "" || known, "status", "is not a valid status")
	v.check(f.Severity >= 0 && f.Severity <= 5, "severity", "must be between 1 and 5")
	v.check(f.RuleID == "" || parseID(f.RuleID).Valid, "rule_id", "must be a UUID")
	v.check(f.Limit >= 1 && f.Limit <= maxAlertPage, "limit", "must be between 1 and %d", maxAlertPage)
	var beforeTime *time.Time
	var beforeID pgtype.UUID
	if f.Before != nil {
		beforeTime, beforeID = &f.Before.CreatedAt, parseID(f.Before.ID)
		v.check(beforeID.Valid, "cursor", "is invalid")
	}
	if err := v.err(); err != nil {
		return nil, err
	}

	rows, _ := s.pool.Query(ctx, "SELECT "+alertColumns+` FROM alerts
		WHERE ($1::text = '' OR status = $1) AND ($2::smallint = 0 OR severity = $2) AND ($3::uuid IS NULL OR rule_id = $3)
			AND ($4::timestamptz IS NULL OR (created_at, id) < ($4, $5::uuid))
			AND created_at >= coalesce($7::timestamptz, '-infinity') AND created_at < coalesce($8::timestamptz, 'infinity')
			AND ($9::text = '' OR group_key = $9 OR id IN (SELECT alert_id FROM alert_groups WHERE group_key = $9))
		ORDER BY created_at DESC, id DESC LIMIT $6`,
		f.Status, f.Severity, parseID(f.RuleID), beforeTime, beforeID, f.Limit, f.From, f.To, f.GroupKey)
	alerts, err := pgx.CollectRows(rows, pgx.RowToStructByName[Alert])
	if err != nil {
		return nil, fmt.Errorf("list alerts: %w", safeError(ctx, err))
	}
	return alerts, nil
}

// SeverityCount는 심각도 하나의 Alert 수다.
type SeverityCount struct {
	Severity int16 `json:"value"`
	Count    int64 `json:"count"`
}

// CountOpenAlerts는 open인 Alert를 심각도마다 세어 높은 것부터 반환한다. Alert가 없는 심각도는 빠진다.
func (s *Store) CountOpenAlerts(ctx context.Context) ([]SeverityCount, error) {
	rows, _ := s.pool.Query(ctx, "SELECT severity, count(*) FROM alerts WHERE status = $1 GROUP BY severity ORDER BY severity DESC", StatusOpen)
	counts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[SeverityCount])
	if err != nil {
		return nil, fmt.Errorf("count open alerts: %w", safeError(ctx, err))
	}
	return counts, nil
}

// GetAlert은 Alert가 없으면 ErrNotFound를 반환한다.
func (s *Store) GetAlert(ctx context.Context, id string) (Alert, error) {
	rows, _ := s.pool.Query(ctx, "SELECT "+alertColumns+" FROM alerts WHERE id = $1", parseID(id))
	alert, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Alert])
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	if err != nil {
		return Alert{}, fmt.Errorf("get alert: %w", safeError(ctx, err))
	}
	return alert, nil
}

// SetAlertStatus는 보통 Alert의 상태를 바꾼다. Alert가 없으면 ErrNotFound, 허용하지 않는 전이면 ErrTransition을 반환한다.
// 묶음 Alert면 본 그룹의 수를 알 수 없으므로 event.ValidationError를 반환한다.
func (s *Store) SetAlertStatus(ctx context.Context, by Actor, id, status string) (Alert, error) {
	return s.setAlertStatus(ctx, by, id, status, nil)
}

// SetGroupedAlertStatus는 묶음 Alert의 상태를 바꾸고 화면에서 본 그룹의 수를 확인한 것으로 남긴다. 이미 investigating이어도
// investigating을 받아 확인한 수만 고친다. 닫으려는데 본 뒤에 그룹이 더해졌으면 *GroupsChangedError를, 보통 Alert면 ErrNotGrouped를,
// 지금보다 큰 수면 event.ValidationError를 반환한다. 나머지는 SetAlertStatus와 같다.
func (s *Store) SetGroupedAlertStatus(ctx context.Context, by Actor, id, status string, groupCount int32) (Alert, error) {
	return s.setAlertStatus(ctx, by, id, status, &groupCount)
}

func (s *Store) setAlertStatus(ctx context.Context, by Actor, id, status string, seen *int32) (Alert, error) {
	previous, known := previousStatuses[status]
	var v validator
	v.check(known, "status", "is not a valid status")
	if err := v.err(); err != nil {
		return Alert{}, err
	}
	var alert Alert
	var refused error // 입력값이 없는 오류라 safeError를 거치지 않는다.
	err := s.change(ctx, "set alert status", func(tx pgx.Tx) error {
		// 먼저 잠가야 동시에 바꿔도 한쪽만 성공하고, 견준 그룹 수가 바꿀 때까지 그대로다. 그룹을 더하는 기록도 이 행을 먼저 잠근다.
		rows, _ := tx.Query(ctx, "SELECT "+alertColumns+" FROM alerts WHERE id = $1 FOR NO KEY UPDATE", parseID(id))
		before, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Alert])
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		grouped := before.GroupCount > 0
		if !grouped && seen != nil {
			return ErrNotGrouped
		}
		confirming := grouped && status == StatusInvestigating && before.Status == status
		if !confirming && !slices.Contains(previous, before.Status) {
			return ErrTransition
		}
		if grouped {
			v.check(seen != nil, "group_count", "is required for this alert")
			v.check(seen == nil || *seen >= 1 && *seen <= before.GroupCount, "group_count", "must be between 1 and the current group_count")
			if refused = v.err(); refused != nil {
				return refused
			}
			if status == StatusClosed && *seen != before.GroupCount {
				groups, err := readGroups(ctx, tx, id, *seen, before.GroupCount-*seen)
				if err != nil {
					return err
				}
				refused = &GroupsChangedError{before, groups}
				return refused
			}
		}
		// 오래된 화면이 작은 수를 보내도 앞의 확인은 남는다. 보통 Alert의 수는 0 그대로다.
		rows, _ = tx.Query(ctx, "UPDATE alerts SET status = $2, confirmed_group_count = greatest(confirmed_group_count, $3), updated_at = "+s.clock+`
			WHERE id = $1 RETURNING `+alertColumns, parseID(id), status, seen)
		if alert, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Alert]); err != nil {
			return err
		}
		if confirming && alert.ConfirmedGroupCount == before.ConfirmedGroupCount {
			return nil
		}
		return s.auditAlert(ctx, tx, by, actionAlertStatus, alert, "status", [2]string{before.Status, status})
	})
	if refused != nil {
		return Alert{}, refused
	}
	if err != nil {
		return Alert{}, err
	}
	return alert, nil
}

// changedAlert은 바꾼 Alert와 바꾼 열의 앞의 값이다.
type changedAlert struct {
	Alert
	Before string
}

// auditAlert은 어느 규칙의 어떤 그룹이었는지, 묶음 Alert의 상태나 담당자면 그때의 그룹 수도 함께 적는다. 규칙이 지워진 뒤에도 기록만으로 알 수 있어야 한다.
func (s *Store) auditAlert(ctx context.Context, tx pgx.Tx, by Actor, action string, alert Alert, key string, value any) error {
	detail := map[string]any{"rule_id": alert.RuleID, "rule_name": alert.RuleName, "group_key": alert.GroupKey, key: value}
	if alert.GroupCount > 0 {
		detail["group_count"] = alert.GroupCount
	}
	return s.audit(ctx, tx, by, action, alert.ID, detail)
}

// SetAlertAssignee는 상태와 관계없이 담당자만 바꾼다. 빈 문자열이면 담당자를 비운다. 동시에 바꾸면 나중 것이 남는다.
// Alert가 없으면 ErrNotFound를 반환한다. 담당자가 그대로면 감사 로그에 적지 않는다.
func (s *Store) SetAlertAssignee(ctx context.Context, by Actor, id, assignee string) (Alert, error) {
	var v validator
	v.text("assignee", assignee, 0, 200)
	if err := v.err(); err != nil {
		return Alert{}, err
	}
	var alert Alert
	err := s.change(ctx, "set alert assignee", func(tx pgx.Tx) error {
		rows, _ := tx.Query(ctx, "UPDATE alerts SET assignee = $2, updated_at = "+s.clock+" WHERE id = $1 RETURNING "+alertColumns+", old.assignee AS before",
			parseID(id), assignee)
		changed, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[changedAlert])
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		alert = changed.Alert
		if changed.Before == assignee {
			return nil
		}
		return s.auditAlert(ctx, tx, by, actionAlertAssignee, alert, "assignee", [2]string{changed.Before, assignee})
	})
	if err != nil {
		return Alert{}, err
	}
	return alert, nil
}

// AlertNote는 Alert에 덧붙인 메모다. 고치거나 지우지 않는다.
type AlertNote struct {
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}

// AddAlertNote는 메모를 덧붙인다. alerts의 행은 바꾸지 않는다.
// Alert가 없으면 ErrNotFound, 이미 MaxAlertNotes개면 ErrNoteLimit를 반환한다. 감사 로그에는 메모의 내용 대신 번호를 적는다.
func (s *Store) AddAlertNote(ctx context.Context, by Actor, id, body string) (AlertNote, error) {
	var v validator
	v.text("body", body, 1, 4096)
	v.check(body == "" || strings.TrimSpace(body) != "", "body", "must not be blank")
	if err := v.err(); err != nil {
		return AlertNote{}, err
	}
	// CreateSavedSearch처럼 잠그지 않고 센다. 동시에 덧붙이면 그 요청 수만큼 상한을 넘을 수 있지만 다음 메모부터는 막힌다.
	var note AlertNote
	err := s.change(ctx, "add alert note", func(tx pgx.Tx) error {
		var noteID int64
		alert := Alert{ID: id}
		err := tx.QueryRow(ctx, `
			WITH alert AS (SELECT id, rule_id, rule_name, group_key FROM alerts WHERE id = $1),
			note AS (
				INSERT INTO alert_notes (alert_id, body, created_at)
				SELECT id, $2::text, `+s.clock+` FROM alert
				WHERE (SELECT count(*) FROM alert_notes WHERE alert_id = $1) < $3
				RETURNING id, body, created_at
			)
			SELECT note.id, body, created_at, alert.id, rule_id, rule_name, group_key FROM note, alert`, parseID(id), body, MaxAlertNotes).
			Scan(&noteID, &note.Body, &note.CreatedAt, &alert.ID, &alert.RuleID, &alert.RuleName, &alert.GroupKey)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoteLimit
		}
		if err != nil {
			return err
		}
		return s.auditAlert(ctx, tx, by, actionAlertNote, alert, "note_id", noteID)
	})
	if errors.Is(err, ErrNoteLimit) {
		if _, err := s.GetAlert(ctx, id); err != nil {
			return AlertNote{}, err
		}
	}
	if err != nil {
		return AlertNote{}, err
	}
	return note, nil
}

// ListAlertNotes는 Alert의 메모를 오래된 것부터 모두 반환한다. Alert가 없어도 빈 목록이다.
func (s *Store) ListAlertNotes(ctx context.Context, id string) ([]AlertNote, error) {
	rows, _ := s.pool.Query(ctx, "SELECT body, created_at FROM alert_notes WHERE alert_id = $1 ORDER BY created_at, id", parseID(id))
	notes, err := pgx.CollectRows(rows, pgx.RowToStructByName[AlertNote])
	if err != nil {
		return nil, fmt.Errorf("list alert notes: %w", safeError(ctx, err))
	}
	return notes, nil
}
