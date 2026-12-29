package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/app"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/config"
)

func TestWriteMailbotConfigAndAgents(t *testing.T) {
	home := t.TempDir()
	// Create two fake agent directories and one non-agent directory.
	for _, name := range []string{"lottolabs@localmaxxing.com", "assistant@localmaxxing.com"} {
		dir := filepath.Join(home, "agents", name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "agent.json"), []byte(`{"address":"`+name+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.MkdirAll(filepath.Join(home, "agents", "incomplete"), 0o700)

	agents := ListLocalAgents(home)
	if len(agents) != 2 || agents[0] != "assistant@localmaxxing.com" || agents[1] != "lottolabs@localmaxxing.com" {
		t.Fatalf("ListLocalAgents = %v, want sorted [assistant@..., lottolabs@...]", agents)
	}

	mc := config.Mail{
		Home:            home,
		DefaultRoute:    "answer",
		Receptionist:    "qwen3-4b",
		Answer:          "qwen3-8b",
		SystemPrompt:    "Be concise.",
		MaxTokens:       512,
		DisableThinking: true,
		EscalateCommand: []string{"/usr/local/bin/action"},
	}
	path, err := WriteMailbotConfig(mc, "http://127.0.0.1:7777/v1", "EMX_MAIL_API_KEY", "EMX_MAIL_API_KEY")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got mailbotFile
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, raw)
	}
	if got.DefaultRoute != "answer" {
		t.Fatalf("defaultRoute = %q, want answer", got.DefaultRoute)
	}
	if got.Receptionist == nil || got.Receptionist.Model != "qwen3-4b" || got.Receptionist.URL != "http://127.0.0.1:7777/v1" || got.Receptionist.APIKeyEnv != "EMX_MAIL_API_KEY" {
		t.Fatalf("unexpected receptionist: %+v", got.Receptionist)
	}
	if got.Answer == nil || got.Answer.Model != "qwen3-8b" || got.Answer.MaxTokens != 512 || got.Answer.SystemPrompt != "Be concise." {
		t.Fatalf("unexpected answer: %+v", got.Answer)
	}
	if got.Answer.ExtraBody == nil {
		t.Fatalf("expected extraBody for DisableThinking=true")
	}
	if got.Escalate == nil || len(got.Escalate.Command) != 1 || got.Escalate.Command[0] != "/usr/local/bin/action" {
		t.Fatalf("unexpected escalate: %+v", got.Escalate)
	}
}

func TestMailSupervisorAndAPI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell stub for mmx")
	}
	tmp := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmp, "cfg"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(tmp, "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmp, "cache"))

	mmxHome := filepath.Join(tmp, "mmx-home")
	fakeMMX := filepath.Join(tmp, "fake-mmx")
	script := "#!/bin/sh\necho \"fake mmx serve started home=$MMX_HOME\"\ntrap 'echo fake mmx stopping; exit 0' INT TERM\nwhile true; do sleep 1; done\n"
	if err := os.WriteFile(fakeMMX, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	a, err := app.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	gw := New(a, log.New(io.Discard, "", 0))
	gw.AllowOpen = true
	defer gw.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gw.startMail(ctx)

	ts := httptest.NewServer(gw.Handler())
	defer ts.Close()

	// PUT /emx/v1/mail enables supervision and sets receptionist + answer models.
	payload, _ := json.Marshal(config.Mail{
		Enabled:         true,
		Binary:          fakeMMX,
		Home:            mmxHome,
		DefaultRoute:    "notify",
		Receptionist:    "qwen3-4b",
		Answer:          "qwen3-8b",
		DisableThinking: true,
	})
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/emx/v1/mail", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("PUT /emx/v1/mail: status %d: %s", resp.StatusCode, b)
	}

	// Wait briefly for fake-mmx to start and emit its log line.
	deadline := time.Now().Add(3 * time.Second)
	var st MailStatus
	for time.Now().Before(deadline) {
		r, err := http.Get(ts.URL + "/emx/v1/mail")
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Config config.Mail `json:"config"`
			Status MailStatus  `json:"status"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		r.Body.Close()
		st = body.Status
		if st.Running && st.PID > 0 && len(st.Logs) > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !st.Running || st.PID == 0 {
		t.Fatalf("expected fake mmx serve to be running, got %+v", st)
	}
	if !strings.Contains(strings.Join(st.Logs, "\n"), "fake mmx serve started") {
		t.Fatalf("expected fake mmx log line, got %v", st.Logs)
	}
	if _, err := os.Stat(filepath.Join(mmxHome, "mailbot.json")); err != nil {
		t.Fatalf("expected mailbot.json to be written: %v", err)
	}

	// POST /emx/v1/mail/stop disables and stops the child cleanly.
	stopReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/emx/v1/mail/stop", strings.NewReader("{}"))
	stopReq.Header.Set("Content-Type", "application/json")
	stopResp, err := http.DefaultClient.Do(stopReq)
	if err != nil {
		t.Fatal(err)
	}
	stopResp.Body.Close()
	if stopResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /emx/v1/mail/stop: status %d", stopResp.StatusCode)
	}
	if gw.mailStatusSnapshot().Running {
		t.Fatalf("expected mmx serve to be stopped after /emx/v1/mail/stop")
	}
}
