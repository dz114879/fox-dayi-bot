package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"fox-dayi-bot/internal/catalog"
	"fox-dayi-bot/templates"
)

const noticeSeedJSON = `{
  "Third": "第三方 API 正文",
  "Cloud": "付费云酒馆正文",
  "Flush": "劝冲水正文",
  "Verify": "重新验证指引",
  "Appeal": "规则与申诉说明",
  "Public": "通用公开说明",
  "Specific": {"plug": "假插头专属说明"}
}`

type noticeErrorWriter struct{ err error }

func (w noticeErrorWriter) Write([]byte) (int, error) { return 0, w.err }

func TestNoticeCLI(t *testing.T) {
	if os.Getenv("FOX_TEST_NOTICES") == "1" {
		os.Args = append([]string{os.Args[0]}, flag.Args()...)
		main()
		os.Exit(0)
	}

	config := writeConfig(t, testConfig)
	dbPath := noticeDBPath(config)
	invalidUTF8 := append([]byte(`{"Third":"A","Cloud":"B","Flush":"C","Verify":"V","Appeal":"R","Public":"`), 0xff)
	invalidUTF8 = append(invalidUTF8, []byte(`"}`)...)

	t.Run("invalid input", func(t *testing.T) {
		for _, tc := range []struct {
			name, file, want string
		}{
			{"unknown field", writeNoticeFile(t, []byte(`{"Third":"A","Cloud":"B","Flush":"C","Verify":"V","Appeal":"R","Extra":1}`)), "请核对初始化 JSON 格式及字段"},
			{"invalid UTF-8", writeNoticeFile(t, invalidUTF8), "请提供 UTF-8 JSON 文件"},
			{"missing file", filepath.Join(t.TempDir(), "absent.json"), "读取文案文件失败"},
			{"trailing data", writeNoticeFile(t, []byte(noticeSeedJSON+"{}")), "请核对初始化 JSON 格式及字段"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				stdout, stderr, code := runNoticeCLI(t, "-config", config, "-notice-file", tc.file, "-init-notices")
				if code != 1 || stdout != "" || !strings.Contains(stderr, tc.want) {
					t.Fatalf("code=%d stdout=%q stderr=%q, want reason %q", code, stdout, stderr, tc.want)
				}
				if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("invalid input touched database: %v", err)
				}
			})
		}
	})

	t.Run("init without notice file", func(t *testing.T) {
		_, stderr, code := runNoticeCLI(t, "-init-notices")
		if code != 2 || !strings.Contains(stderr, "Usage of") || !strings.Contains(stderr, "-notice-file") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("preview does not write database", func(t *testing.T) {
		seed := writeNoticeFile(t, []byte(noticeSeedJSON))
		stdout, stderr, code := runNoticeCLI(t, "-config", config, "-notice-file", seed)
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		var preview templates.Set
		if err := json.Unmarshal([]byte(stdout), &preview); err != nil {
			t.Fatalf("preview output is not catalog JSON: %v\n%s", err, stdout)
		}
		if preview.Default != "third" || preview.Public != "通用公开说明" || preview.Verify != "重新验证指引" || preview.Appeal != "规则与申诉说明" {
			t.Fatalf("unexpected preview catalog: %+v", preview)
		}
		if i := preview.ReasonIndex("plug"); i < 0 || preview.Reasons[i].Public != "假插头专属说明" {
			t.Fatalf("preview lost specific public explanation: %+v", preview.Reasons)
		}
		if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("preview touched database: %v", err)
		}
	})

	t.Run("init imports once and refuses overwrite", func(t *testing.T) {
		seed := writeNoticeFile(t, []byte(noticeSeedJSON))
		stdout, stderr, code := runNoticeCLI(t, "-config", config, "-notice-file", seed, "-init-notices")
		if code != 0 || stderr != "" || !strings.Contains(stdout, "文案已初始化") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		first := loadNoticeCatalog(t, dbPath)
		if first.Revision != 1 || first.Default != "third" || first.Public != "通用公开说明" || first.Essays[0].Body != "第三方 API 正文" {
			t.Fatalf("unexpected imported catalog: %+v", first)
		}
		if i := first.ReasonIndex("plug"); i < 0 || first.Reasons[i].Public != "假插头专属说明" {
			t.Fatalf("import lost specific public explanation: %+v", first.Reasons)
		}

		replacement := writeNoticeFile(t, []byte(`{"Third":"新正文","Cloud":"B","Flush":"C","Verify":"V","Appeal":"R","Public":"新公开说明"}`))
		stdout, stderr, code = runNoticeCLI(t, "-config", config, "-notice-file", replacement, "-init-notices")
		if code != 1 || stdout != "" || !strings.Contains(stderr, "文案已初始化或数据库写入失败，未覆盖原配置") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if second := loadNoticeCatalog(t, dbPath); !reflect.DeepEqual(first, second) {
			t.Fatalf("overwrite attempt changed catalog:\nfirst=%+v\nsecond=%+v", first, second)
		}
	})
}

func TestNoticePreviewWriteError(t *testing.T) {
	seed := writeNoticeFile(t, []byte(noticeSeedJSON))
	want := errors.New("stdout unavailable")
	config := writeConfig(t, testConfig)
	for _, confirm := range []bool{false, true} {
		err := initializeNotices(t.Context(), config, seed, confirm, noticeErrorWriter{want})
		if !errors.Is(err, want) || strings.Contains(err.Error(), "已初始化") != confirm {
			t.Fatalf("confirm=%t: %v", confirm, err)
		}
	}
	if got := loadNoticeCatalog(t, noticeDBPath(config)); got.Revision != 1 {
		t.Fatal("missing committed catalog after output failure")
	}
}

func runNoticeCLI(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestNoticeCLI$", "--"}, args...)...)
	cmd.Env = []string{"FOX_TEST_NOTICES=1"}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.String(), stderr.String(), 0
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("run notice CLI %v: %v", args, err)
	}
	return stdout.String(), stderr.String(), exit.ExitCode()
}

func writeNoticeFile(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "notices.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func noticeDBPath(config string) string {
	return filepath.Join(filepath.Dir(config), "db", "fox.sqlite")
}

func loadNoticeCatalog(t *testing.T, path string) templates.Set {
	t.Helper()
	store, err := catalog.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	c, err := templates.Load(t.Context(), store.DB())
	if err != nil {
		t.Fatal(err)
	}
	return c
}
