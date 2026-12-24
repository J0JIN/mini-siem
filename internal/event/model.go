// Package event는 정규화 이벤트와 입력 검증을 정의한다.
package event

import (
	"encoding/json"
	"net/netip"
	"time"
)

// DefaultTenant는 인증이 없는 MVP에서 모든 이벤트에 할당하는 테넌트다.
const DefaultTenant = "default"

// Event는 저장소에 들어가는 정규화 이벤트다.
type Event struct {
	ID          string          `json:"id"`
	TenantID    string          `json:"tenant_id"`
	Timestamp   time.Time       `json:"timestamp"`
	IngestedAt  time.Time       `json:"ingested_at"`
	SourceType  string          `json:"source_type"`
	Source      string          `json:"source"`
	Host        string          `json:"host,omitempty"`
	Severity    uint8           `json:"severity"`
	Category    string          `json:"category,omitempty"`
	Action      string          `json:"action,omitempty"`
	Message     string          `json:"message"`
	SrcIP       netip.Addr      `json:"src_ip,omitzero"`
	DstIP       netip.Addr      `json:"dst_ip,omitzero"`
	Username    string          `json:"username,omitempty"`
	ProcessName string          `json:"process_name,omitempty"`
	EventCode   string          `json:"event_code,omitempty"`
	Tags        []string        `json:"tags,omitempty"`
	Attributes  json.RawMessage `json:"attributes"`
	Raw         json.RawMessage `json:"raw,omitempty"` // 검색 목록에서는 읽지 않아 비어 있다.

	// AttributesOverhead는 ClickHouse가 attributes를 펼칠 때 원문 외에 더 쓰는 바이트 수의 추정치다.
	// Parse가 채우며, 저장할 때 batch를 나누는 데만 쓴다.
	AttributesOverhead int `json:"-"`

	// StableID는 같은 요청을 다시 보내도 ID가 같다는 뜻이다. 클라이언트가 ID나 Idempotency-Key를 준 경우다.
	StableID bool `json:"-"`
}
