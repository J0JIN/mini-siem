// Command generator produces sample auth/network/endpoint events for load testing.
package main

import "log/slog"

func main() {
	// 이 커맨드는 나중에 API의 /events 엔드포인트로 가짜 로그를 대량
	// 전송해서 부하 테스트를 돕는 역할을 한다 (M1: "auth/network/endpoint
	// 샘플 로그 생성기 작성"). 아직 그 로직이 없어서 지금은 자리만
	// 잡아두는 상태임을 로그로 남긴다.
	//
	// ponytail: sample log generator not implemented yet.
	slog.Info("generator: not implemented yet")
}
