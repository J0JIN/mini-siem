// Package web은 정적 웹 UI를 API 바이너리에 포함한다.
package web

import "embed"

// Assets는 임베디드 웹 파일이다.
//
//go:embed index.html assets
var Assets embed.FS
