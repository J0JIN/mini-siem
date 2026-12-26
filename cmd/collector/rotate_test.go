package main

import (
	"compress/gzip"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const missed = "rotated file was not read"

// 두 번 이상 교체되면 가운데 파일은 읽지 않지만 반드시 알려야 한다.
func TestMissedRotation(t *testing.T) {
	rename := func(f *fixture) { f.rotate() }
	copyTruncate := func(f *fixture) { f.copyTruncate() }
	for name, rotate := range map[string]func(f *fixture){"이름 변경": rename, "copytruncate": copyTruncate} {
		twice := func(f *fixture) {
			f.append(f.path, "둘\n")
			rotate(f)
			f.append(f.path, "가운데\n")
			rotate(f)
			f.append(f.path, "넷\n")
		}
		check := func(t *testing.T, f *fixture) {
			t.Helper()
			f.want("하나", "둘", "넷")
			f.wantLog(missed, true)
			if n := strings.Count(f.logs.String(), missed); n != 1 || !strings.Contains(f.logs.String(), `app.log.1"`) {
				t.Errorf("경고 %d번\n%s", n, f.logs.String())
			}
		}
		inBubble(t, name+" 꺼진 동안", func(t *testing.T, f *fixture) {
			f.append(f.path, "하나\n")
			f.during()
			twice(f)
			f.during()
			check(t, f)
		})
		inBubble(t, name+" API 중단 중", func(t *testing.T, f *fixture) {
			f.append(f.path, "하나\n")
			f.intercept = func(http.ResponseWriter, *http.Request) error { return errors.New("connection refused") }
			f.during(func() { twice(f) }, func() { f.intercept = nil })
			check(t, f)
		})
		inBubble(t, name+" 따라잡는 동안", func(t *testing.T, f *fixture) {
			f.append(f.path, "하나\n")
			f.intercept = func(w http.ResponseWriter, r *http.Request) error {
				f.intercept = nil
				twice(f)
				f.api.ServeHTTP(w, r)
				return nil
			}
			f.during()
			check(t, f)
		})
	}
	inBubble(t, "가운데 파일과 새 파일의 수정 시각이 같음", func(t *testing.T, f *fixture) {
		f.append(f.path, "하나\n")
		f.during()
		f.rotate()
		f.append(f.path, "가운데\n")
		f.rotate()
		f.append(f.path, "둘\n")
		info, err := os.Stat(f.path)
		f.must(err)
		f.must(os.Chtimes(f.path+".1", info.ModTime(), info.ModTime()))
		f.during()
		f.want("하나", "둘")
		if n := strings.Count(f.logs.String(), missed); n != 1 {
			t.Errorf("경고 %d번", n)
		}
	})
	inBubble(t, "압축된 가운데 파일", func(t *testing.T, f *fixture) {
		f.append(f.path, "하나\n")
		f.during()
		f.rotate()
		f.append(f.path+".gz", "app.log를 압축한 내용")
		f.append(f.path, "둘\n")
		f.during()
		f.want("하나", "둘")
		f.wantLog(`app.log.gz"`, true)
	})
	// 확인한 줄이 없으면 비교할 내용도 없다.
	for name, first := range map[string]string{"빈 파일": "", "끝나지 않은 첫 줄": "앞"} {
		inBubble(t, name, func(t *testing.T, f *fixture) {
			f.append(f.path, first)
			time.Sleep(time.Hour) // 켜기 전에 쓴 내용이다.
			f.during()
			if first == "" {
				f.append(f.path, "빠진 줄\n")
			}
			f.rotate()
			f.append(f.path, "새 줄\n")
			f.during()
			f.want("새 줄")
			f.wantLog(missed, true)
		})
	}
	inBubble(t, "새 파일을 읽기 시작한 뒤 이전 파일에 쓴 줄", func(t *testing.T, f *fixture) {
		f.append(f.path, "하나\n")
		f.during(func() { f.rotate(); f.append(f.path, "끝나지 않은") },
			func() { f.append(f.path+".1", "늦은 줄\n"); f.append(f.path, " 줄\n") })
		f.want("하나", "끝나지 않은 줄")
		f.wantLog(missed, true)
	})
}

// 새 파일에 아직 읽을 줄이 없어도 켜자마자 확인하고, 같은 경고를 되풀이하지 않는다.
func TestCheckOnStart(t *testing.T) {
	inBubble(t, "가운데 파일", func(t *testing.T, f *fixture) {
		f.append(f.path, "")
		f.during()
		f.append(f.path, "빠진 줄\n")
		f.rotate()
		f.append(f.path, "")
		f.during(func() { f.wantLog(missed, true); f.append(f.path, "새 줄\n") })
		f.want("새 줄")
		if n := strings.Count(f.logs.String(), missed); n != 1 {
			t.Errorf("경고 %d번", n)
		}
	})
	inBubble(t, "머리말만 있는 새 파일", func(t *testing.T, f *fixture) {
		f.append(f.path, "머리말\n")
		f.during()
		f.append(f.path, "둘\n")
		f.rotate()
		f.append(f.path, "머리말\n")
		f.during()
		f.want("머리말")
		f.wantLog(missed, true)
	})
}

// 새 파일을 연 직후에 또 교체돼도 그 파일을 읽으므로 알리지 않는다.
func TestNextFileRotated(t *testing.T) {
	inBubble(t, "교체", func(t *testing.T, f *fixture) {
		f.append(f.path, "하나\n")
		next, err := openFile(f.path)
		f.must(err)
		defer next.Close()
		f.rotate()
		c := &collector{path: f.path, logger: slog.New(slog.NewJSONHandler(&f.logs, nil))}
		c.warnMissed(time.Time{}, state{}, next)
		f.wantLog("lost", false)
		c.warnMissed(time.Time{}, state{})
		f.wantLog(missed, true)
	})
}

// 한 번만 교체했으면 경고가 없어야 한다.
func TestNoFalseAlarm(t *testing.T) {
	inBubble(t, "빈 파일 교체", func(t *testing.T, f *fixture) {
		f.append(f.path, "")
		f.during()
		f.copyTruncate()
		f.append(f.path, "하나\n")
		f.during()
		f.want("하나")
		f.wantLog("lost", false)
	})
	inBubble(t, "이름이 비슷한 상태 파일", func(t *testing.T, f *fixture) {
		f.stateName = "app.log.state"
		f.append(f.path, "하나\n")
		f.during(func() { f.rotate(); f.append(f.path, "둘\n") })
		f.want("하나", "둘")
		f.wantLog("lost", false)
	})
	inBubble(t, "새 파일이 생긴 뒤 이전 파일에 쓴 줄을 읽음", func(t *testing.T, f *fixture) {
		f.append(f.path, "하나\n")
		f.during(func() {
			f.rotate()
			f.append(f.path, "끝나지 않은")
			f.append(f.path+".1", "늦은 줄\n")
		}, func() { f.append(f.path, " 줄\n") })
		f.want("하나", "늦은 줄", "끝나지 않은 줄")
		f.wantLog("lost", false)
	})
	for name, rotate := range map[string]func(f *fixture){
		"이름 변경":        func(f *fixture) { f.rotate() },
		"copytruncate": func(f *fixture) { f.copyTruncate() },
		"날짜 접미사":       func(f *fixture) { f.must(os.Rename(f.path, filepath.Join(f.dir, "app-20000101.log"))) },
		"압축하는 중": func(f *fixture) {
			f.rotate()
			f.append(f.path+".1.gz", "아직 다 쓰지 않은 압축본")
		},
		"압축본이 옆에 있음": func(f *fixture) {
			f.rotate()
			data, err := os.ReadFile(f.path + ".1")
			f.must(err)
			out, err := os.Create(f.path + ".1.gz")
			f.must(err)
			zip := gzip.NewWriter(out)
			_, err = zip.Write(data)
			f.must(errors.Join(err, zip.Close(), out.Close()))
			info, err := os.Stat(f.path + ".1")
			f.must(err)
			f.must(os.Chtimes(f.path+".1.gz", info.ModTime(), info.ModTime())) // gzip과 logrotate는 수정 시각을 유지한다.
		},
	} {
		for _, running := range []bool{true, false} {
			inBubble(t, fmt.Sprintf("%s 실행 중=%v", name, running), func(t *testing.T, f *fixture) {
				f.append(f.path+".1", "예전 줄\n")
				f.append(filepath.Join(f.dir, "app-error.log"), "다른 로그\n")
				f.append(f.path, "하나\n")
				change := func() {
					f.append(f.path, "둘\n")
					rotate(f)
					f.append(f.path, "셋\n")
				}
				if running {
					f.during(change)
				} else {
					f.during()
					change()
				}
				f.during(func() { f.append(f.path, "넷\n") })
				f.want("하나", "둘", "셋", "넷")
				f.wantLog("lost", false)
			})
		}
	}
}

// 새 파일이 이전 파일과 같은 머리말로 시작하면 구분할 수 없다. 옮기지 않고 이어 읽으며 한 번만 알린다.
func TestSameHeader(t *testing.T) {
	check := func(t *testing.T, f *fixture) {
		t.Helper()
		f.want("머리말", "셋", "넷")
		if n := strings.Count(f.logs.String(), "may be lost"); n != 1 || !strings.Contains(f.logs.String(), `app.log.1"`) {
			t.Errorf("경고 %d번\n%s", n, f.logs.String())
		}
	}
	for name, rotate := range map[string]func(f *fixture){
		"이름 변경": func(f *fixture) { f.rotate() }, "copytruncate": func(f *fixture) { f.copyTruncate() },
	} {
		change := func(f *fixture) {
			f.append(f.path, "둘\n")
			rotate(f)
			f.append(f.path, "머리말\n셋\n")
		}
		inBubble(t, name+" 꺼진 동안", func(t *testing.T, f *fixture) {
			f.append(f.path, "머리말\n")
			f.during()
			change(f)
			f.during(func() { f.append(f.path, "넷\n") })
			check(t, f)
		})
		inBubble(t, name+" 응답을 잃고 꺼진 동안", func(t *testing.T, f *fixture) {
			f.append(f.path, "머리말\n")
			f.intercept = func(_ http.ResponseWriter, r *http.Request) error {
				f.api.ServeHTTP(httptest.NewRecorder(), r)
				return errors.New("connection reset")
			}
			stop := f.start()
			synctest.Wait()
			f.must(stop())
			f.intercept = nil
			f.logs.Reset()
			time.Sleep(time.Minute)
			change(f)
			f.during(func() { f.append(f.path, "넷\n") })
			check(t, f)
		})
	}
	// API가 멈춰 있는 동안에는 파일을 보지 못하므로 다시 확인한다.
	inBubble(t, "API 중단 중 copytruncate", func(t *testing.T, f *fixture) {
		f.append(f.path, "머리말\n")
		f.intercept = func(http.ResponseWriter, *http.Request) error { return errors.New("connection refused") }
		f.during(func() {
			f.append(f.path, "둘\n")
			f.copyTruncate()
			f.append(f.path, "머리말\n셋\n")
		}, func() { f.intercept = nil }, func() { f.append(f.path, "넷\n") })
		check(t, f)
	})
	// 요청이 한 번에 성공해도 오래 걸렸으면 그동안 파일을 보지 못했다.
	change := func(f *fixture) {
		f.append(f.path, "둘\n")
		f.copyTruncate()
		f.append(f.path, "머리말\n셋\n")
	}
	inBubble(t, "느린 응답 중 copytruncate", func(t *testing.T, f *fixture) {
		f.append(f.path, "머리말\n")
		f.intercept = func(w http.ResponseWriter, r *http.Request) error {
			f.intercept = nil
			time.Sleep(5 * time.Second)
			change(f)
			f.api.ServeHTTP(w, r)
			return nil
		}
		f.during(func() { f.append(f.path, "넷\n") })
		check(t, f)
	})
	inBubble(t, "짧은 재시도 중 copytruncate", func(t *testing.T, f *fixture) {
		f.append(f.path, "머리말\n")
		f.intercept = func(w http.ResponseWriter, _ *http.Request) error {
			f.intercept = nil
			time.Sleep(time.Second) // 재시도까지 더해도 maxStepGap보다 짧다.
			change(f)
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return nil
		}
		f.during(func() { f.append(f.path, "넷\n") })
		check(t, f)
		if len(f.requestedAt) < 2 || f.requestedAt[1].Sub(f.requestedAt[0]) >= maxStepGap {
			t.Errorf("재시도가 짧지 않다: %v", f.requestedAt)
		}
	})
	inBubble(t, "상태 저장이 막힌 동안 copytruncate", func(t *testing.T, f *fixture) {
		f.append(f.path, "머리말\n")
		blocker := f.statePath() + tmpSuffix
		f.intercept = func(w http.ResponseWriter, r *http.Request) error {
			f.intercept = nil
			f.must(os.Mkdir(blocker, 0o700))
			f.api.ServeHTTP(w, r)
			return nil
		}
		f.during(func() { change(f); f.must(os.Remove(blocker)) }, func() { f.append(f.path, "넷\n") })
		check(t, f)
	})
}

// 지금 파일이 상태와 맞으면 앞부분이 같은 옆 파일로 옮기지 않는다. 옮기면 다른 로그가 섞이거나 처음부터 중복된다.
func TestStayOnCurrentFile(t *testing.T) {
	for _, running := range []bool{true, false} {
		for name, beside := range map[string]func(f *fixture){
			"배너가 같은 다른 로그": func(f *fixture) {
				f.append(filepath.Join(f.dir, "app2.log"), "배너\n다른 로그\n")
				f.append(filepath.Join(f.dir, "app-2.log"), "배너\n다른 로그\n")
			},
			"복사한 뒤 추가": func(f *fixture) {
				for _, name := range []string{"app-copy1.log", "app.log.1"} {
					f.append(filepath.Join(f.dir, name), "배너\n하나\n복사본에만 있는 줄\n")
				}
			},
			"크기를 먼저 잡는 복사가 진행 중": func(f *fixture) {
				f.append(f.path+".1", "배너\n"+strings.Repeat("\x00", 5000))
			},
		} {
			inBubble(t, fmt.Sprintf("%s 실행 중=%v", name, running), func(t *testing.T, f *fixture) {
				f.append(f.path, "배너\n")
				if running {
					f.during(func() { beside(f); f.append(f.path, "하나\n") }, func() { beside(f); f.append(f.path, "둘\n") })
				} else {
					f.during()
					beside(f)
					f.append(f.path, "하나\n")
					f.during(func() { f.append(f.path, "둘\n") })
				}
				f.want("배너", "하나", "둘")
				if running {
					f.wantLog("lost", false) // 파일을 계속 보고 있었으므로 복사본임을 안다.
				}
			})
		}
	}
	inBubble(t, "교체 직후 이전 파일에 늦게 쓴 줄", func(t *testing.T, f *fixture) {
		f.append(f.path, "배너\n하나\n")
		f.during(func() { f.rotate(); f.append(f.path, "배너\n") },
			func() { f.append(f.path+".1", "늦은 줄\n"); f.append(f.path, "둘\n") })
		f.want("배너", "하나", "배너", "둘")
	})
}

// 새 파일을 열 수 없어도 이전 파일의 남은 줄은 보낸다.
func TestUnreadableNewFile(t *testing.T) {
	for _, running := range []bool{true, false} {
		inBubble(t, fmt.Sprintf("실행 중=%v", running), func(t *testing.T, f *fixture) {
			f.append(f.path, "하나\n")
			change := func() {
				f.append(f.path, "둘\n")
				f.rotate()
				f.must(os.Mkdir(f.path, 0o700))
			}
			sent := func() { f.want("하나", "둘") }
			fix := func() { sent(); f.must(os.Remove(f.path)); f.append(f.path, "셋\n") }
			if running {
				f.during(change, func() { f.append(f.path+".1", "늦은 줄\n") }, func() {
					f.want("하나", "둘", "늦은 줄")
					f.must(os.Remove(f.path))
					f.append(f.path, "셋\n")
				})
				f.want("하나", "둘", "늦은 줄", "셋")
			} else {
				f.during()
				change()
				f.during(fix)
				f.want("하나", "둘", "셋")
			}
			f.wantLog("file problem", true)
			f.wantLog("lost", false)
			f.wantLog("may be stored twice", !running) // 복사본을 읽었을 수도 있다.
		})
	}
}

// 잠깐 열 수 없는 동안 옆의 복사본을 이전 파일로 보면, 풀린 뒤 처음부터 다시 보낸다.
func TestBrieflyLockedFile(t *testing.T) {
	wait := func(d time.Duration) { time.Sleep(d); synctest.Wait() }
	// lock은 20초 동안 파일을 열 수 없게 한다. 한 번은 openRetries보다 짧고 두 번을 더하면 길다.
	lock := func(f *fixture, added string) {
		body, err := os.ReadFile(f.path)
		f.must(err)
		f.write(f.path, "") // 읽는 중이면 닫고 다시 열게 한다.
		f.must(os.Remove(f.path))
		f.must(os.Mkdir(f.path, 0o700))
		wait(20 * time.Second)
		f.must(os.Remove(f.path))
		f.append(f.path, string(body)+added)
		wait(20 * time.Second)
	}
	inBubble(t, "켤 때와 실행 중", func(t *testing.T, f *fixture) {
		f.append(f.path, "하나\n둘\n")
		f.during()
		f.append(f.path+".bak", "하나\n둘\n")
		f.must(os.Rename(f.path, filepath.Join(f.dir, "kept")))
		f.must(os.Mkdir(f.path, 0o700))
		stop := f.start()
		wait(20 * time.Second)
		f.must(os.Remove(f.path))
		f.must(os.Rename(filepath.Join(f.dir, "kept"), f.path))
		wait(20 * time.Second)
		lock(f, "셋\n")
		f.must(stop())
		f.want("하나", "둘", "셋")
		f.wantLog("stored twice", false)
	})
	inBubble(t, "한도를 넘긴 뒤 다시", func(t *testing.T, f *fixture) {
		f.append(f.path, "하나\n")
		f.during()
		f.append(f.path, "둘\n")
		f.rotate()
		f.must(os.Mkdir(f.path, 0o700))
		stop := f.start()
		wait(40 * time.Second)
		f.must(os.Remove(f.path))
		f.append(f.path, "셋\n")
		wait(10 * time.Second)
		f.append(f.path+".bak", "셋\n")
		lock(f, "넷\n")
		f.must(stop())
		f.want("하나", "둘", "셋", "넷")
	})
	inBubble(t, "파일이 없으면 바로 옆 파일을 읽음", func(t *testing.T, f *fixture) {
		f.append(f.path, "하나\n")
		f.during()
		f.append(f.path, "둘\n")
		f.rotate()
		stop := f.start()
		wait(time.Second)
		f.must(stop())
		f.want("하나", "둘")
		f.wantLog("stored twice", false)
	})
}

func TestRotatedName(t *testing.T) {
	for base, names := range map[string]struct{ yes, no []string }{
		"app.log": {
			[]string{"app.log.1", "app.log.2.gz", "app.log-20261225", "app.log.old", "app.log.bak", "app-2026-12-25T01-02-03.000.log", "app.1.log", "app_20261225.log"},
			[]string{"app2.log", "app21.log", "app-error.log", "app-copy1.log", "app.txt", "apple.log", "app", "app-", "my-app.log.1"},
		},
		"syslog":   {[]string{"syslog.1", "syslog.2.gz", "syslog-20261225"}, []string{"syslog-ng.log", "syslog2", "syslogd.1", "syslog.conf"}},
		"messages": {[]string{"messages-20261225", "messages.1"}, []string{"messages.old", "messages-error"}},
	} {
		for _, name := range names.yes {
			if !rotatedName(name, base) {
				t.Errorf("%s의 교체된 파일 %s를 놓친다", base, name)
			}
		}
		for _, name := range names.no {
			if rotatedName(name, base) {
				t.Errorf("%s를 %s의 교체된 파일로 본다", name, base)
			}
		}
	}
}

func TestSeveralMatches(t *testing.T) {
	inBubble(t, "내용이 다른 파일", func(t *testing.T, f *fixture) {
		f.append(f.path, "하나\n")
		f.during()
		f.append(f.path, "둘\n")
		f.rotate()
		f.append(filepath.Join(f.dir, "app.log.old"), "하나\n더 크고 나중에 바뀐 다른 파일\n")
		f.append(f.path, "셋\n")
		f.during()
		f.want("하나", "둘", "셋")
		f.wantLog("several rotated files match", true)
	})
	inBubble(t, "이미 읽은 예전 파일", func(t *testing.T, f *fixture) {
		f.append(f.path+".1", "하나\n아주 오래전에 읽은 파일\n")
		time.Sleep(time.Hour)
		f.append(f.path, "하나\n")
		f.during()
		f.append(f.path, "둘\n")
		f.rotate()
		f.append(f.path, "셋\n")
		s, err := loadState(f.statePath(), f.path)
		f.must(err)
		old, err1 := os.Stat(f.path + ".2")
		ours, err2 := os.Stat(f.path + ".1")
		f.must(errors.Join(err1, err2))
		if !old.ModTime().Before(s.ReadAt) || !ours.ModTime().After(s.ReadAt) {
			t.Fatalf("시각의 순서가 다르다: %s, %s, %s", old.ModTime(), s.ReadAt, ours.ModTime())
		}
		f.during()
		f.want("하나", "둘", "셋")
	})
	// 머리말이 같으면 먼저 교체된 파일에 읽지 않은 줄이 있다.
	inBubble(t, "머리말이 같은 두 파일", func(t *testing.T, f *fixture) {
		f.append(f.path, "머리말\n")
		f.during()
		f.append(f.path, "둘\n")
		f.rotate()
		f.append(f.path, "머리말\n가운데\n")
		f.rotate()
		f.append(f.path, "셋\n")
		f.during()
		f.want("머리말", "둘", "셋")
		f.wantLog(missed, true)
	})
}

// 파일을 넘어가면 읽지 못한 횟수를 다시 센다.
func TestUnreadableCountResets(t *testing.T) {
	inBubble(t, "초기화", func(t *testing.T, f *fixture) {
		f.append(f.path, "하나\n")
		c := &collector{path: f.path, statePath: f.statePath(), logger: slog.New(slog.DiscardHandler), client: &http.Client{Transport: f},
			url: "http://test/api/v1/events/bulk", token: tokenValue, text: f.text, state: newState(f.path, time.Now())}
		defer c.closeFile()
		step := func() {
			t.Helper()
			if _, err := c.step(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		step()
		for _, change := range []func(){
			func() { f.rotate(); f.append(f.path, "둘\n") },       // step에서 넘어간다.
			func() { c.closeFile(); f.write(f.path, "다른 내용\n") }, // locate에서 새로 시작한다.
		} {
			c.unreadable = map[string]int{f.path + ".1": rotatedRetries}
			change()
			step()
			if len(c.unreadable) != 0 {
				t.Errorf("횟수가 남았다: %v", c.unreadable)
			}
			step()
		}
	})
}

// 잠깐 열 수 없는 파일은 기다리고, 끝내 열 수 없으면 알리고 넘어간다. 다른 프로그램이 독점해서 연 것과 같다.
func TestUnreadableRotatedFile(t *testing.T) {
	setup := func(f *fixture) (block, unblock func()) {
		f.append(f.path, "하나\n")
		f.during()
		f.append(f.path, "둘\n")
		f.rotate()
		f.append(f.path, "셋\n")
		if runtime.GOOS != "windows" {
			if os.Geteuid() == 0 {
				f.t.Fatal("root는 권한 오류를 만들 수 없다")
			}
			return func() { f.must(os.Chmod(f.path+".1", 0)) }, func() { f.must(os.Chmod(f.path+".1", 0o600)) }
		}
		var held *os.File
		return func() {
			var err error
			held, err = lockFile(f.path + ".1")
			f.must(err)
		}, func() { f.must(held.Close()) }
	}
	inBubble(t, "잠깐", func(t *testing.T, f *fixture) {
		block, unblock := setup(f)
		block()
		stop := f.start()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		unblock()
		time.Sleep(10 * time.Second)
		f.must(stop())
		f.want("하나", "둘", "셋")
		f.wantLog("may be lost", false)
	})
	inBubble(t, "계속", func(t *testing.T, f *fixture) {
		block, unblock := setup(f)
		block()
		f.during(func() {}, func() { f.append(f.path, "넷\n") })
		unblock()
		f.want("하나", "셋", "넷")
		f.wantLog("giving up, lines may be lost", true)
	})
}

// 앞뒤 어느 한쪽만 달라도 다른 파일이다.
func TestFingerprintBothEnds(t *testing.T) {
	head, middle, tail := strings.Repeat("h", 1500)+"\n", strings.Repeat("m", 1500)+"\n", strings.Repeat("t", 1500)+"\n"
	for name, changed := range map[string]string{
		"앞만 다름": "H" + head[1:] + middle + tail,
		"뒤만 다름": head + middle + tail[:1499] + "T\n",
	} {
		inBubble(t, name, func(t *testing.T, f *fixture) {
			f.append(f.path, head+middle+tail)
			f.during()
			f.must(os.Remove(f.path))
			f.append(f.path, changed)
			f.during()
			want := strings.Split(strings.TrimSpace(head+middle+tail+changed), "\n")
			f.want(want...)
			f.wantLog("may be lost", true)
		})
	}
}

// README의 방법으로 건너뛸 때 batch의 앞이나 뒤가 긴 줄의 가운데여도 다른 줄이 빠지거나 꼬리가 저장되지 않는다.
func TestSkipAroundLongLine(t *testing.T) {
	// batch가 끝난 뒤 줄 하나로 보일 만큼만 남는 길이다.
	long := strings.Repeat("z", (maxBatchBytes/maxLineBytes+1)*maxLineBytes+1000)
	for name, tc := range map[string]struct{ before, after string }{
		"긴 줄의 가운데에서 시작": {long, "꼬리\n거부\n"},
		"긴 줄의 가운데에서 끝남": {"", "거부\n" + long},
	} {
		inBubble(t, name, func(t *testing.T, f *fixture) {
			f.append(f.path, tc.before)
			f.during()
			f.append(f.path, tc.after)
			refuse := func(w http.ResponseWriter, _ *http.Request) error { w.WriteHeader(422); return nil }
			f.intercept = refuse
			stop := f.start()
			time.Sleep(time.Minute)
			if err := stop(); !errors.Is(err, errRefused) {
				t.Fatal(err)
			}
			f.skipBatch()
			f.intercept = nil
			if tc.before == "" {
				f.append(f.path, "꼬리\n")
			}
			f.append(f.path, "다음\n")
			f.during()
			f.want("다음")
		})
	}
}

func TestOwnFilesFoldCase(t *testing.T) {
	_, _, err := parseFlags([]string{"-file=App.LOG", "-state=app.log"}, new(strings.Builder))
	if (err != nil) != (runtime.GOOS == "windows") {
		t.Error(err)
	}
	if runtime.GOOS != "windows" {
		return
	}
	inBubble(t, "대소문자만 다른 경로", func(t *testing.T, f *fixture) {
		f.append(f.path, "하나\n")
		f.during()
		f.path = filepath.Join(f.dir, "APP.LOG")
		f.append(f.path, "둘\n")
		f.during()
		f.want("하나", "둘")
		f.wantLog("lost", false)
	})
}
