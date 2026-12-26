// Command admin manages accounts and ingest tokens on the server and shows the audit log.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"minisiem/internal/auth"
	"minisiem/internal/metastore"
	"minisiem/internal/platform/config"
	"minisiem/internal/platform/database"
)

const storeTimeout = 10 * time.Second

const usage = `사용법: admin user create|password|disable 아이디
        admin token create|disable 이름
        admin audit [-user 아이디] [-from 시각] [-to 시각] [-limit 건수]

user create와 user password는 비밀번호를 표준 입력으로 받는다. token create는 토큰을 표준 출력에 한 번만 보여 준다.
audit은 감사 로그를 최근 것부터 100건 보여 준다. 시각은 2026-12-26T09:00:00+09:00처럼 쓰고 -limit는 1000까지다.`

var errUsage = errors.New(usage)

func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("config load failed", "error", err)
		os.Exit(1)
	}
	pool, err := database.OpenPostgres(context.Background(), cfg.PostgresDSN)
	if err != nil {
		slog.Error("postgres setup failed", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	err = run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, metastore.New(pool))
	switch {
	case errors.Is(err, errUsage):
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	case err != nil:
		fmt.Fprintln(os.Stderr, "실패:", err)
		os.Exit(1)
	}
}

// run의 오류와 안내에는 비밀번호로 잘못 넣은 인자가 있을 수 있어 인자를 그대로 쓰지 않는다. 예외는 저장에 성공한 이름뿐이다.
func run(args []string, stdin *os.File, stdout, notes io.Writer, store *metastore.Store) error {
	if len(args) > 0 && args[0] == "audit" {
		return audit(args[1:], stdout, notes, store)
	}
	if len(args) != 3 {
		return errUsage
	}
	command, name := args[0]+" "+args[1], args[2]
	var password auth.Password
	switch command {
	case "user create", "user password":
		var err error
		if password, err = readPassword(stdin); err != nil {
			return err
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), storeTimeout)
	defer cancel()
	var err error
	var done string
	switch command {
	case "user create":
		err, done = store.CreateUser(ctx, metastore.AdminCommand, name, password), "계정을 만들었습니다"
	case "user password":
		err, done = store.SetPassword(ctx, metastore.AdminCommand, name, password), "비밀번호를 바꾸고 이 계정의 세션을 모두 끝냈습니다. 계정은 켜져 있습니다"
	case "user disable":
		err, done = store.DisableUser(ctx, metastore.AdminCommand, name), "계정을 끄고 이 계정의 세션을 모두 끝냈습니다"
	case "token create":
		token := auth.NewSecret()
		if err = store.CreateIngestToken(ctx, metastore.AdminCommand, name, auth.Digest(token)); err == nil {
			fmt.Fprintln(stdout, token)
		}
		done = "수집 토큰을 만들었습니다. 다시 볼 수 없으니 지금 옮겨 두세요"
	case "token disable":
		err, done = store.DisableIngestToken(ctx, metastore.AdminCommand, name), "수집 토큰을 껐습니다"
	default:
		return errUsage
	}
	if errors.Is(err, metastore.ErrNotFound) {
		return errors.New("그 이름의 계정이나 토큰이 없습니다")
	}
	if errors.Is(err, metastore.ErrExists) {
		return errors.New("같은 이름이 있습니다. 끈 것의 이름도 다시 쓸 수 없습니다")
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(notes, "%s: %s\n", name, done)
	return nil
}

// audit은 감사 로그를 한 줄에 한 건씩 시각, 한 사람, 한 일, 대상, 내용의 순서로 보여 준다.
func audit(args []string, stdout, notes io.Writer, store *metastore.Store) error {
	filter := metastore.AuditFilter{}
	at := func(target **time.Time) func(string) error {
		return func(value string) error {
			t, err := time.Parse(time.RFC3339, value)
			*target = &t
			return err
		}
	}
	flags := flag.NewFlagSet("audit", flag.ContinueOnError)
	flags.SetOutput(io.Discard) // 잘못 넣은 인자를 그대로 보여 주지 않는다.
	flags.Func("user", "", func(value string) error {
		if value == "" { // 셸 변수가 비었을 때 모든 사람의 기록을 거른 것처럼 보이지 않는다.
			return errUsage
		}
		filter.Actor = value
		return nil
	})
	flags.Func("from", "", at(&filter.From))
	flags.Func("to", "", at(&filter.To))
	flags.IntVar(&filter.Limit, "limit", 100, "")
	if flags.Parse(args) != nil || flags.NArg() > 0 || filter.Limit < 1 || filter.Limit > metastore.MaxAuditEntries {
		return errUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), storeTimeout)
	defer cancel()
	entries, more, err := store.ListAudit(ctx, filter)
	if err != nil {
		return err
	}
	for _, e := range entries {
		line := fmt.Sprintf("%s %s %s %s %s", e.At.UTC().Format("2006-01-02T15:04:05.000000Z"), cmp.Or(e.Actor, "-"), e.Action, cmp.Or(e.Target, "-"), e.Detail)
		if _, err := fmt.Fprintln(stdout, printable(line)); err != nil {
			return errors.New("출력하지 못했습니다")
		}
	}
	if len(entries) == 0 {
		fmt.Fprintln(notes, "조건에 맞는 기록이 없습니다")
	}
	if more {
		fmt.Fprintf(notes, "최근 %d건만 보였습니다. 더 보려면 -limit를 늘리거나 기간을 좁히세요\n", len(entries))
	}
	return nil
}

// printable은 줄바꿈, 터미널 제어 문자, 글의 방향을 바꾸거나 보이지 않는 문자를 \u로 바꾼다. 규칙과 그룹에는 로그에서 온 값이 있다.
func printable(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsPrint(r) {
			b.WriteRune(r)
			continue
		}
		for _, unit := range utf16.AppendRune(nil, r) { // JSON의 표기와 같다.
			fmt.Fprintf(&b, "\\u%04x", unit)
		}
	}
	return b.String()
}

// readPassword는 표준 입력 전체를 비밀번호로 읽는다. 끝의 줄바꿈 하나와, Windows PowerShell 5.1이 UTF-8로 넘길 때 맨 앞에 붙이는 BOM 하나는 뺀다.
func readPassword(stdin *os.File) (auth.Password, error) {
	// 터미널에서 바로 치면 비밀번호가 화면에 남는다.
	if info, err := stdin.Stat(); err != nil || info.Mode()&os.ModeCharDevice != 0 {
		return auth.Password{}, errors.New("비밀번호는 화면에 남지 않게 파이프로 넘기세요. 방법은 README의 '계정과 수집 토큰'에 있습니다")
	}
	data, err := io.ReadAll(io.LimitReader(stdin, 1<<16))
	if err != nil {
		return auth.Password{}, errors.New("표준 입력을 읽지 못했습니다")
	}
	password := strings.TrimPrefix(string(data), "\uFEFF")
	return auth.NewPassword(strings.TrimSuffix(strings.TrimSuffix(password, "\n"), "\r"))
}
