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
		f.want("머리말", "둘", "머리말")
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
		c.warnMissed(time.Time{}, next)
		f.wantLog("lost", false)
		c.warnMissed(time.Time{}, nil)
		f.wantLog(missed, true)
	})
}

// 한 번만 교체했으면 경고가 없어야 한다.
func TestNoFalseAlarm(t *testing.T) {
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

// 새 파일이 이전 파일과 같은 머리말로 시작해도 이전 파일의 나머지와 새 파일의 머리말을 읽는다.
func TestSameHeader(t *testing.T) {
	for name, rotate := range map[string]func(f *fixture){
		"이름 변경": func(f *fixture) { f.rotate() }, "copytruncate": func(f *fixture) { f.copyTruncate() },
	} {
		inBubble(t, name+" 꺼진 동안", func(t *testing.T, f *fixture) {
			f.append(f.path, "머리말\n")
			f.during()
			f.append(f.path, "둘\n")
			rotate(f)
			f.append(f.path, "머리말\n셋\n")
			f.during()
			f.want("머리말", "둘", "머리말", "셋")
		})
		inBubble(t, name+" 두 번", func(t *testing.T, f *fixture) {
			f.append(f.path, "머리말\n")
			f.during()
			f.append(f.path, "둘\n")
			rotate(f)
			f.append(f.path, "머리말\n가운데 파일의 긴 내용\n")
			rotate(f)
			f.append(f.path, "머리말\n셋\n")
			f.during()
			f.want("머리말", "둘", "머리말", "셋")
			f.wantLog(missed, true)
		})
	}
	inBubble(t, "API 중단 중 copytruncate", func(t *testing.T, f *fixture) {
		f.append(f.path, "머리말\n")
		f.intercept = func(http.ResponseWriter, *http.Request) error { return errors.New("connection refused") }
		f.during(func() {
			f.append(f.path, "둘\n")
			f.copyTruncate()
			f.append(f.path, "머리말\n셋\n")
		}, func() { f.intercept = nil })
		f.want("머리말", "둘", "머리말", "셋")
	})
	// 이전 파일에 더 읽을 줄이 없으면 복사본과 구분할 수 없다.
	inBubble(t, "구분할 수 없음", func(t *testing.T, f *fixture) {
		f.append(f.path, "머리말\n")
		f.during()
		time.Sleep(time.Hour)
		f.copyTruncate()
		f.append(f.path, "머리말\n둘\n")
		f.during(func() { f.append(f.path, "셋\n") })
		f.want("머리말", "둘", "셋")
		if n := strings.Count(f.logs.String(), "may be lost"); n != 1 {
			t.Errorf("경고 %d번", n)
		}
	})
}

func TestSeveralMatches(t *testing.T) {
	inBubble(t, "앞부분뿐인 백업", func(t *testing.T, f *fixture) {
		f.append(f.path, "하나\n")
		f.during()
		f.append(f.path, "둘\n")
		f.append(filepath.Join(f.dir, "app-backup1.log"), "하나\n둘\n")
		f.append(f.path, "셋\n")
		f.rotate()
		f.append(f.path, "넷\n")
		f.during()
		f.want("하나", "둘", "셋", "넷")
	})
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
		f.during()
		f.want("하나", "둘", "셋")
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

// 저장은 됐지만 응답을 잃은 batch가 있어도 머리말이 같은 새 파일과 구분한다.
func TestSameHeaderResend(t *testing.T) {
	inBubble(t, "재전송", func(t *testing.T, f *fixture) {
		f.append(f.path, "머리말\n")
		f.intercept = func(_ http.ResponseWriter, r *http.Request) error {
			f.api.ServeHTTP(httptest.NewRecorder(), r)
			return errors.New("connection reset")
		}
		stop := f.start()
		synctest.Wait()
		f.must(stop())
		f.intercept = nil
		time.Sleep(time.Minute)
		f.append(f.path, "둘\n")
		f.rotate()
		f.append(f.path, "머리말\n셋\n")
		f.during()
		f.want("머리말", "둘", "머리말", "셋")
	})
}
