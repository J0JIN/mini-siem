package authlog

import (
	"time"

	"minisiem/internal/event"
)

// Zone은 시간대가 없는 시각을 해석할 규칙이다. 상태 파일에 남겨, 다시 켤 때 PC의 시간대가 달라져도 같은 시각이 되게 한다.
// 시간대의 이름은 Windows에서 알 수 없어 UTC와의 차이를 남긴다.
type Zone []Offset

// Offset은 From부터 적용되는 UTC와의 차이다.
type Offset struct {
	From    time.Time `json:"from"`
	Seconds int       `json:"seconds"`
}

// ZoneAt은 now의 시간대에서 API가 받는 시각의 범위에 적용되는 차이를 모은다. 서머타임이 바뀌는 때면 둘 이상이다.
func ZoneAt(now time.Time) Zone {
	const day = 24 * time.Hour
	var zone Zone
	end := now.Add(event.MaxFutureSkew + day)
	for t := now.Add(-event.Retention - day); ; {
		_, seconds := t.Zone()
		zone = append(zone, Offset{From: t.UTC(), Seconds: seconds})
		_, next := t.ZoneBounds()
		if next.IsZero() || next.After(end) {
			return zone
		}
		t = next
	}
}

// at은 벽시계 시각 wall(UTC로 표시)을 실제 시각으로 바꾼다. 서머타임이 끝나 두 번 나오는 시각은 near에 가까운 쪽이다.
func (z Zone) at(wall, near time.Time) time.Time {
	var best time.Time
	for i, o := range z {
		t := wall.Add(-time.Duration(o.Seconds) * time.Second)
		if i > 0 && t.Before(o.From) || i < len(z)-1 && !t.Before(z[i+1].From) {
			continue
		}
		if best.IsZero() || t.Sub(near).Abs() < best.Sub(near).Abs() {
			best = t
		}
	}
	if best.IsZero() { // 서머타임이 시작돼 건너뛴 시각이다.
		return wall.Add(-time.Duration(z[len(z)-1].Seconds) * time.Second)
	}
	return best
}

// resolve는 연도가 없는 시각의 연도를 정한다. API가 허용하는 만큼 앞선 시계까지는 올해나 내년으로 보고, 더 앞서면 지난
// 시각이다. 그래서 1월에 읽은 12월 줄은 작년, 시계가 조금 앞선 장비가 12월 31일에 쓴 1월 1일 줄은 내년이 된다.
func (z Zone) resolve(wall, readAt time.Time) (time.Time, bool) {
	if len(z) == 0 {
		return time.Time{}, false
	}
	// 2월 29일은 최대 8년 전(1896~1904년 같은 때)에 있다.
	for year := readAt.UTC().Year() + 1; year >= readAt.UTC().Year()-8; year-- {
		d := time.Date(year, wall.Month(), wall.Day(), wall.Hour(), wall.Minute(), wall.Second(), 0, time.UTC)
		if d.Day() != wall.Day() {
			continue
		}
		if t := z.at(d, readAt); !t.After(readAt.Add(event.MaxFutureSkew)) {
			return t, true
		}
	}
	return time.Time{}, false
}
