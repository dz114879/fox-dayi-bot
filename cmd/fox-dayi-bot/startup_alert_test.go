package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
)

type mockWebhook struct{}

func (mockWebhook) RoundTrip(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	fmt.Fprintln(os.Stdout, "attempt:", string(body))
	return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
}

// Run the service's first startup command with a broken config and a fake transport.
func TestServiceConfigFailureAlert(t *testing.T) {
	if os.Getenv("FOX_TEST_STARTUP") == "1" {
		http.DefaultTransport = mockWebhook{}
		os.Args = append([]string{os.Args[0]}, flag.Args()...)
		main()
		return
	}
	unit, err := os.ReadFile("../../deploy/fox-dayi-bot.service")
	if err != nil {
		t.Fatal(err)
	}
	var args []string
	for line := range strings.Lines(string(unit)) {
		key, command, _ := strings.Cut(line, "=")
		if key == "ExecStartPre" || key == "ExecStart" {
			args = strings.Fields(command)[1:]
			break
		}
	}
	if len(args) < 2 || args[0] != "-config" {
		t.Fatal("missing service configuration")
	}
	args[1] = writeConfig(t, "invalid")
	for _, tc := range []struct {
		args     []string
		attempts int
	}{{args, 1}, {[]string{"-config", args[1], "-check"}, 0}} {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestServiceConfigFailureAlert$", "--"}, tc.args...)...)
		cmd.Env = []string{"FOX_TEST_STARTUP=1", "FOX_ALERT_WEBHOOK=https://discord.com/api/webhooks/1/mock-secret"}
		out, err := cmd.CombinedOutput()
		if err == nil || cmd.ProcessState.ExitCode() != 1 || bytes.Count(out, []byte("attempt:")) != tc.attempts || bytes.Contains(out, []byte("mock-secret")) || !bytes.Contains(out, []byte("Fox 启动或运行失败")) {
			t.Fatalf("args=%v, err=%v, logs=%s", tc.args, err, out)
		}
	}
}
