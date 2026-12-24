package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"time"
)

const (
	// 끝에서부터 burstEvery건마다 burstLen건은 같은 외부 IP의 연속된 로그인 실패다.
	// 5분 동안 5회라는 기본 탐지 규칙에 걸리며, 마지막 묶음은 시간 범위의 끝에서 끝난다.
	burstEvery = 200
	burstLen   = 8
	burstStep  = 10 * time.Second

	users = 2000
)

// logEvent는 수집 API가 받는 이벤트다. 모든 값은 합성이다.
type logEvent struct {
	Timestamp   string         `json:"timestamp"`
	SourceType  string         `json:"source_type"`
	Source      string         `json:"source"`
	Host        string         `json:"host"`
	Severity    int            `json:"severity"`
	Category    string         `json:"category"`
	Action      string         `json:"action"`
	Message     string         `json:"message"`
	SrcIP       string         `json:"src_ip"`
	DstIP       string         `json:"dst_ip,omitempty"`
	Username    string         `json:"username,omitempty"`
	ProcessName string         `json:"process_name,omitempty"`
	EventCode   string         `json:"event_code,omitempty"`
	Tags        []string       `json:"tags,omitempty"`
	Attributes  map[string]any `json:"attributes"`
}

// generator는 순번만으로 이벤트를 만든다. 요청을 나누는 방식과 관계없이 결과가 같고 이벤트를 쌓아 두지 않는다.
type generator struct {
	seed  uint64
	count int
	end   time.Time
	span  time.Duration
}

// body는 first부터 n건을 NDJSON으로 만든다.
func (g generator) body(first, n int) []byte {
	var out []byte
	for i := first; i < first+n; i++ {
		line, err := json.Marshal(g.event(i))
		if err != nil {
			panic(err) // 고정된 타입이라 실패하지 않는다.
		}
		out = append(append(out, line...), '\n')
	}
	return out
}

// event는 i번째 이벤트를 만든다. 순번이 클수록 최근이다.
func (g generator) event(i int) logEvent {
	r := rand.New(rand.NewPCG(g.seed, uint64(i)))
	fromEnd := g.count - 1 - i
	interval := g.span / time.Duration(g.count)
	at := g.end.Add(-interval * time.Duration(fromEnd))

	var ev logEvent
	if pos := fromEnd % burstEvery; pos < burstLen {
		step := min(burstStep, g.span/burstLen)
		// 묶음의 마지막 이벤트를 기준으로 거꾸로 배치하되 시간 범위를 벗어나지 않게 한다.
		last := g.end.Add(-min(interval*time.Duration(fromEnd-pos), g.span-(burstLen-1)*step))
		at = last.Add(-step * time.Duration(pos))
		attacker := rand.New(rand.NewPCG(g.seed, ^uint64(fromEnd/burstEvery)))
		server := 1 + attacker.IntN(3)
		ev = login(r, r.IntN(users), externalIP(attacker), fmt.Sprintf("bastion-%02d", server), serverIP(server), false)
		ev.Tags = append(ev.Tags, "external")
	} else {
		switch p := r.IntN(100); {
		case p < 40:
			n, ip := workstation(r)
			server := 11 + r.IntN(20)
			ev = login(r, n, ip, fmt.Sprintf("app-%02d", server), serverIP(server), p >= 4)
		case p < 80:
			ev = network(r, p < 48)
		default:
			ev = endpoint(r, p == 80)
		}
	}
	ev.Timestamp = at.UTC().Format("2006-01-02T15:04:05.000Z")
	return ev
}

func login(r *rand.Rand, n int, srcIP, host, dstIP string, ok bool) logEvent {
	user, port := username(n), 49152+r.IntN(16384)
	ev := logEvent{
		SourceType: "auth", Source: "sshd", Host: host, Severity: 1, Category: "authentication", Action: "success",
		Message: fmt.Sprintf("accepted password for %s from %s port %d", user, srcIP, port),
		SrcIP:   srcIP, DstIP: dstIP, Username: user, ProcessName: "sshd", Tags: []string{"ssh"},
		Attributes: map[string]any{"auth_method": "password", "src_port": port},
	}
	if !ok {
		ev.Severity, ev.Action = 3, "failure"
		ev.Message = fmt.Sprintf("failed password for %s from %s port %d", user, srcIP, port)
		ev.Attributes["reason"] = "bad_password"
	}
	return ev
}

func network(r *rand.Rand, blocked bool) logEvent {
	ev := logEvent{SourceType: "network", Source: "firewall", Host: fmt.Sprintf("fw-%02d", 1+r.IntN(4)), Category: "network"}
	if blocked {
		port := []int{22, 445, 3389, 8080}[r.IntN(4)]
		ev.Severity, ev.Action, ev.SrcIP, ev.DstIP = 2, "blocked", externalIP(r), serverIP(1+r.IntN(50))
		ev.Message = fmt.Sprintf("blocked inbound tcp connection from %s to %s port %d", ev.SrcIP, ev.DstIP, port)
		ev.Tags = []string{"inbound"}
		ev.Attributes = map[string]any{"protocol": "tcp", "dst_port": port, "rule": "deny-inbound"}
		return ev
	}
	_, ip := workstation(r)
	domain := []string{"www", "mail", "cdn", "api"}[r.IntN(4)] + []string{".example.com", ".example.net", ".example.org"}[r.IntN(3)]
	ev.Severity, ev.Action, ev.SrcIP, ev.DstIP = 1, "allowed", ip, externalIP(r)
	ev.Message = fmt.Sprintf("allowed outbound tcp connection from %s to %s port 443", ev.SrcIP, domain)
	ev.Tags = []string{"outbound"}
	ev.Attributes = map[string]any{
		"protocol": "tcp", "dst_port": 443, "domain": domain, "bytes_sent": 200 + r.IntN(20_000), "bytes_received": 500 + r.IntN(500_000),
	}
	return ev
}

func endpoint(r *rand.Rand, malware bool) logEvent {
	n, ip := workstation(r)
	ev := logEvent{SourceType: "endpoint", Source: "edr", Host: fmt.Sprintf("ws-%04d", n), SrcIP: ip, Username: username(n)}
	if malware {
		ev.Severity, ev.Category, ev.Action, ev.ProcessName, ev.EventCode = 4, "malware", "blocked", "sample.exe", "1116"
		ev.Message = "malware blocked: Test.Sample.A in sample.exe"
		ev.Tags = []string{"malware"}
		ev.Attributes = map[string]any{"threat_name": "Test.Sample.A", "file_path": `C:\Temp\sample.exe`}
		return ev
	}
	ev.Severity, ev.Category, ev.Action, ev.EventCode = 1, "process", "started", "4688"
	ev.ProcessName = []string{"browser.exe", "editor.exe", "mail.exe", "updater.exe"}[r.IntN(4)]
	ev.Message = "process started: " + ev.ProcessName
	ev.Attributes = map[string]any{"pid": 1000 + 4*r.IntN(8000), "parent_process": "explorer.exe"}
	return ev
}

func username(n int) string { return fmt.Sprintf("user%04d", n) }

// workstation은 사용자 한 명과 그 PC의 고정된 IP를 고른다.
func workstation(r *rand.Rand) (n int, ip string) {
	n = r.IntN(users)
	return n, fmt.Sprintf("10.20.%d.%d", n/250, 1+n%250)
}

func serverIP(n int) string { return fmt.Sprintf("10.20.250.%d", n) }

// externalIP는 문서용 대역(RFC 5737)의 주소다.
func externalIP(r *rand.Rand) string {
	return fmt.Sprintf("%s.%d", []string{"192.0.2", "198.51.100", "203.0.113"}[r.IntN(3)], 1+r.IntN(254))
}
