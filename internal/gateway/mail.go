package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/config"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/runtime"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/settings"
)

const mailLogLines = 60

// mailbot.json schema matching github.com/LottoLottoLotto/mailmaxxing/internal/mailbot.
type mailbotFile struct {
	DefaultRoute string             `json:"defaultRoute,omitempty"`
	Receptionist *mailbotModelEntry `json:"receptionist,omitempty"`
	Answer       *mailbotModelEntry `json:"answer,omitempty"`
	Escalate     *mailbotEscalate   `json:"escalate,omitempty"`
}

type mailbotModelEntry struct {
	URL            string         `json:"url"`
	Model          string         `json:"model"`
	APIKeyEnv      string         `json:"apiKeyEnv,omitempty"`
	SystemPrompt   string         `json:"systemPrompt,omitempty"`
	ContextFile    string         `json:"contextFile,omitempty"`
	MaxTokens      int            `json:"maxTokens,omitempty"`
	TimeoutSeconds int            `json:"timeoutSeconds,omitempty"`
	ExtraBody      map[string]any `json:"extraBody,omitempty"`
}

type mailbotEscalate struct {
	Command []string `json:"command"`
}

// MailStatus describes the live state of the supervised `mmx serve` process.
type MailStatus struct {
	Enabled     bool      `json:"enabled"`
	Running     bool      `json:"running"`
	PID         int       `json:"pid,omitempty"`
	Binary      string    `json:"binary,omitempty"`
	Home        string    `json:"home"`
	MailbotPath string    `json:"mailbot_path"`
	StartedAt   time.Time `json:"started_at,omitempty"`
	Restarts    int       `json:"restarts,omitempty"`
	LastError   string    `json:"last_error,omitempty"`
	Logs        []string  `json:"logs,omitempty"`
}

// ResolveMMXBinary locates the mmx executable: configured path, PATH, ~/.local/bin/mmx, or ~/go/bin/mmx.
func ResolveMMXBinary(configured string) (string, error) {
	if c := strings.TrimSpace(configured); c != "" {
		if strings.ContainsRune(c, os.PathSeparator) {
			if st, err := os.Stat(c); err != nil || st.IsDir() {
				return "", fmt.Errorf("mmx binary %q not found", c)
			}
			return c, nil
		}
		return exec.LookPath(c)
	}
	if p, err := exec.LookPath("mmx"); err == nil {
		return p, nil
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		for _, cand := range []string{
			filepath.Join(home, ".local", "bin", "mmx"),
			filepath.Join(home, "go", "bin", "mmx"),
		} {
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				return cand, nil
			}
		}
	}
	return "", errors.New("mmx binary not found in PATH or ~/.local/bin/mmx (install via: go install github.com/LottoLottoLotto/mailmaxxing/cmd/mmx@latest)")
}

// ListLocalAgents returns the sorted agent addresses configured under mmxHome/agents.
func ListLocalAgents(mmxHome string) []string {
	entries, err := os.ReadDir(filepath.Join(mmxHome, "agents"))
	if err != nil {
		return []string{}
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(mmxHome, "agents", e.Name(), "agent.json")); err == nil {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	if out == nil {
		out = []string{}
	}
	return out
}

// LocalGatewayAPIURL returns the loopback OpenAI-compatible /v1 base URL for a gateway config.
func LocalGatewayAPIURL(gw config.Gateway) string {
	scheme := "http"
	if gw.TLS.Enabled() {
		scheme = "https"
	}
	host := gw.Host
	if host == "" || host == "0.0.0.0" || host == "::" || host == "[::]" {
		host = "127.0.0.1"
	}
	port := gw.Port
	if port <= 0 {
		port = 7777
	}
	return fmt.Sprintf("%s://%s/v1", scheme, net.JoinHostPort(host, fmt.Sprint(port)))
}

// DisableThinkingExtraBody returns the engine-appropriate extraBody map to suppress
// reasoning/thinking tokens for modelName (plus optional extra hints such as engine or source repo).
func DisableThinkingExtraBody(modelName string, hints ...string) map[string]any {
	all := append([]string{modelName}, hints...)
	if UsesReasoningEffortInsteadOfChatTemplateKwargs(all...) {
		return map[string]any{"reasoning_effort": "low"}
	}
	return map[string]any{
		"chat_template_kwargs": map[string]any{"enable_thinking": false},
	}
}

// WriteMailbotConfig writes $MMX_HOME/mailbot.json atomically from m and apiURL.
// recepKeyEnv and answerKeyEnv are optional env var names for Authorization: Bearer.
func WriteMailbotConfig(m config.Mail, apiURL, recepKeyEnv, answerKeyEnv string, modelHints ...map[string][]string) (string, error) {
	if err := m.Validate(); err != nil {
		return "", err
	}
	home := m.ResolvedHome()
	if err := os.MkdirAll(home, 0o700); err != nil {
		return "", fmt.Errorf("creating MMX_HOME %s: %w", home, err)
	}
	var hintsByModel map[string][]string
	if len(modelHints) > 0 {
		hintsByModel = modelHints[0]
	}
	extraFor := func(model string) map[string]any {
		if !m.DisableThinking {
			return nil
		}
		return DisableThinkingExtraBody(model, hintsByModel[model]...)
	}
	doc := mailbotFile{
		DefaultRoute: m.DefaultRoute,
	}
	if strings.TrimSpace(m.Receptionist) != "" {
		recModel := strings.TrimSpace(m.Receptionist)
		doc.Receptionist = &mailbotModelEntry{
			URL:            apiURL,
			Model:          recModel,
			APIKeyEnv:      recepKeyEnv,
			TimeoutSeconds: 20,
			ExtraBody:      extraFor(recModel),
		}
	}
	if strings.TrimSpace(m.Answer) != "" {
		ansModel := strings.TrimSpace(m.Answer)
		maxTok := m.MaxTokens
		if maxTok <= 0 {
			maxTok = 1024
		}
		doc.Answer = &mailbotModelEntry{
			URL:            apiURL,
			Model:          ansModel,
			APIKeyEnv:      answerKeyEnv,
			SystemPrompt:   m.SystemPrompt,
			ContextFile:    m.ContextFile,
			MaxTokens:      maxTok,
			TimeoutSeconds: 120,
			ExtraBody:      extraFor(ansModel),
		}
	}
	if len(m.EscalateCommand) > 0 {
		doc.Escalate = &mailbotEscalate{Command: m.EscalateCommand}
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", err
	}
	data = append(data, '\n')
	dest := filepath.Join(home, "mailbot.json")
	tmp, err := os.CreateTemp(home, ".mailbot-*.json")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return "", err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return "", err
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		os.Remove(tmpPath)
		return "", err
	}
	return dest, nil
}

// mailSupervisor manages the optional `mmx serve` child process owned by Gateway.
type mailSupervisor struct {
	mu          sync.Mutex
	parentCtx   context.Context
	runCancel   context.CancelFunc
	runDone     chan struct{}
	running     bool
	pid         int
	binary      string
	startedAt   time.Time
	restarts    int
	lastError   string
	logs        []string
	mailbotPath string
}

func (m *mailSupervisor) appendLog(line string) {
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.logs = append(m.logs, line)
	if len(m.logs) > mailLogLines {
		m.logs = m.logs[len(m.logs)-mailLogLines:]
	}
}

func loadMailEnvFile() map[string]string {
	out := map[string]string{}
	base := os.Getenv("EMX_HOME")
	if base == "" {
		if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
			base = filepath.Join(xdg, "emx")
		} else if home, err := os.UserHomeDir(); err == nil && home != "" {
			base = filepath.Join(home, ".config", "emx")
		}
	}
	if base == "" {
		return out
	}
	raw, err := os.ReadFile(filepath.Join(base, "mail.env"))
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if k != "" && v != "" {
			out[k] = v
		}
	}
	return out
}

func (g *Gateway) mailKeyEnvs() (recepEnv, answerEnv string, extraEnv []string) {
	// Respect explicit operator-provided scoped keys first (env or ~/.config/emx/mail.env),
	// else fall back to master key when auth is on.
	fileEnv := loadMailEnvFile()
	if v := strings.TrimSpace(os.Getenv("EMX_MAIL_RECEPTIONIST_KEY")); v != "" {
		recepEnv = "EMX_MAIL_RECEPTIONIST_KEY"
	} else if v := fileEnv["EMX_MAIL_RECEPTIONIST_KEY"]; v != "" {
		recepEnv = "EMX_MAIL_RECEPTIONIST_KEY"
		extraEnv = append(extraEnv, "EMX_MAIL_RECEPTIONIST_KEY="+v)
	}
	if v := strings.TrimSpace(os.Getenv("EMX_MAIL_ANSWER_KEY")); v != "" {
		answerEnv = "EMX_MAIL_ANSWER_KEY"
	} else if v := fileEnv["EMX_MAIL_ANSWER_KEY"]; v != "" {
		answerEnv = "EMX_MAIL_ANSWER_KEY"
		extraEnv = append(extraEnv, "EMX_MAIL_ANSWER_KEY="+v)
	}
	if recepEnv != "" || answerEnv != "" {
		return recepEnv, answerEnv, extraEnv
	}
	if v := strings.TrimSpace(os.Getenv("EMX_MAIL_API_KEY")); v != "" {
		return "EMX_MAIL_API_KEY", "EMX_MAIL_API_KEY", nil
	} else if v := fileEnv["EMX_MAIL_API_KEY"]; v != "" {
		return "EMX_MAIL_API_KEY", "EMX_MAIL_API_KEY", []string{"EMX_MAIL_API_KEY=" + v}
	}
	if g.APIKey != "" {
		return "EMX_MAIL_API_KEY", "EMX_MAIL_API_KEY", []string{"EMX_MAIL_API_KEY=" + g.APIKey}
	}
	return "", "", nil
}

// startMail initializes the mail supervisor with the gateway's lifecycle context.
func (g *Gateway) startMail(ctx context.Context) {
	g.mail.mu.Lock()
	g.mail.parentCtx = ctx
	g.mail.mu.Unlock()
	g.syncMail(false)
	go func() {
		<-ctx.Done()
		g.stopMailProcess()
	}()
}

func (g *Gateway) mailModelHints(cfg *config.Config) map[string][]string {
	out := map[string][]string{}
	resolve := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		target := name
		if aliased, ok := cfg.Alias(name); ok {
			target = aliased
			out[name] = append(out[name], target)
		}
		if reg, ok := g.App.RegisteredModel(target); ok {
			out[name] = append(out[name], reg.Engine, reg.Source)
			for eng, av := range reg.Args {
				out[name] = append(out[name], eng, strings.Join(av, " "))
			}
		}
	}
	resolve(cfg.Mail.Receptionist)
	resolve(cfg.Mail.Answer)
	return out
}

// syncMail writes mailbot.json (when mail has any configuration) and ensures `mmx serve`
// matches config.Mail.Enabled. If forceRestart is true and mail is enabled, an already-running
// `mmx serve` is restarted so it picks up the new mailbot.json immediately.
func (g *Gateway) syncMail(forceRestart bool) {
	cfg := g.App.Config()
	mc := cfg.Mail
	recepEnv, answerEnv, extraEnv := g.mailKeyEnvs()

	if mc.Enabled || mc.Receptionist != "" || mc.Answer != "" || mc.DefaultRoute != "" || mc.SystemPrompt != "" || len(mc.EscalateCommand) > 0 {
		path, err := WriteMailbotConfig(mc, LocalGatewayAPIURL(cfg.Gateway), recepEnv, answerEnv, g.mailModelHints(cfg))
		g.mail.mu.Lock()
		if err != nil {
			g.mail.lastError = "mailbot.json: " + err.Error()
			g.Log.Printf("mail: writing mailbot.json: %v", err)
		} else {
			g.mail.mailbotPath = path
		}
		g.mail.mu.Unlock()
	}

	if !mc.Enabled {
		g.stopMailProcess()
		return
	}

	g.mail.mu.Lock()
	parentCtx := g.mail.parentCtx
	alreadyRunning := g.mail.runCancel != nil
	g.mail.mu.Unlock()
	if parentCtx == nil || parentCtx.Err() != nil {
		return
	}
	if alreadyRunning {
		if !forceRestart {
			return
		}
		g.stopMailProcess()
	}
	g.launchMailLoop(parentCtx, mc, extraEnv)
}

func (g *Gateway) stopMailProcess() {
	g.mail.mu.Lock()
	cancel := g.mail.runCancel
	done := g.mail.runDone
	g.mail.runCancel = nil
	g.mail.runDone = nil
	g.mail.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (g *Gateway) launchMailLoop(parentCtx context.Context, mc config.Mail, extraEnv []string) {
	bin, err := ResolveMMXBinary(mc.Binary)
	if err != nil {
		g.mail.mu.Lock()
		g.mail.lastError = err.Error()
		g.mail.binary = ""
		g.mail.mu.Unlock()
		g.Log.Printf("mail: %v", err)
		return
	}

	runCtx, cancel := context.WithCancel(parentCtx)
	done := make(chan struct{})
	g.mail.mu.Lock()
	g.mail.runCancel = cancel
	g.mail.runDone = done
	g.mail.binary = bin
	g.mail.lastError = ""
	g.mail.mu.Unlock()

	go func() {
		defer close(done)
		backoff := 2 * time.Second
		for {
			if runCtx.Err() != nil {
				return
			}
			args := []string{"serve"}
			if strings.TrimSpace(mc.Agent) != "" {
				args = append(args, "--as", strings.TrimSpace(mc.Agent))
			}
			cmd := exec.Command(bin, args...)
			cmd.Env = append(os.Environ(), "MMX_HOME="+mc.ResolvedHome())
			cmd.Env = append(cmd.Env, extraEnv...)

			stdout, err := cmd.StdoutPipe()
			if err != nil {
				g.setMailErr(err)
				return
			}
			stderr, err := cmd.StderrPipe()
			if err != nil {
				g.setMailErr(err)
				return
			}
			if err := cmd.Start(); err != nil {
				g.setMailErr(err)
				g.Log.Printf("mail: starting %s: %v", bin, err)
			} else {
				started := time.Now()
				g.mail.mu.Lock()
				g.mail.running = true
				g.mail.pid = cmd.Process.Pid
				g.mail.startedAt = started
				g.mail.lastError = ""
				g.mail.mu.Unlock()
				g.Log.Printf("mail: started %s %s (pid %d)", bin, strings.Join(args, " "), cmd.Process.Pid)

				var ioWG sync.WaitGroup
				drain := func(r io.Reader) {
					defer ioWG.Done()
					sc := bufio.NewScanner(r)
					for sc.Scan() {
						g.mail.appendLog(sc.Text())
					}
				}
				ioWG.Add(2)
				go drain(stdout)
				go drain(stderr)

				// Forward cancellation as graceful SIGINT so mmx serve finishes in-flight acks cleanly.
				stopDone := make(chan struct{})
				go func() {
					select {
					case <-runCtx.Done():
						_ = cmd.Process.Signal(syscall.SIGINT)
						select {
						case <-stopDone:
						case <-time.After(5 * time.Second):
							_ = cmd.Process.Kill()
						}
					case <-stopDone:
					}
				}()

				ioWG.Wait()
				waitErr := cmd.Wait()
				close(stopDone)

				g.mail.mu.Lock()
				g.mail.running = false
				g.mail.pid = 0
				if runCtx.Err() == nil && waitErr != nil {
					g.mail.lastError = waitErr.Error()
					g.mail.restarts++
				}
				g.mail.mu.Unlock()

				if runCtx.Err() != nil {
					g.Log.Printf("mail: stopped")
					return
				}
				if time.Since(started) > 30*time.Second {
					backoff = 2 * time.Second
				}
				if waitErr != nil {
					g.Log.Printf("mail: mmx serve exited (%v); restarting in %s", waitErr, backoff)
				}
			}

			select {
			case <-runCtx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < 30*time.Second {
				backoff *= 2
				if backoff > 30*time.Second {
					backoff = 30 * time.Second
				}
			}
		}
	}()
}

func (g *Gateway) setMailErr(err error) {
	g.mail.mu.Lock()
	g.mail.lastError = err.Error()
	g.mail.running = false
	g.mail.pid = 0
	g.mail.mu.Unlock()
}

func (g *Gateway) mailStatusSnapshot() MailStatus {
	mc := g.App.Config().Mail
	home := mc.ResolvedHome()
	g.mail.mu.Lock()
	defer g.mail.mu.Unlock()
	logs := make([]string, len(g.mail.logs))
	copy(logs, g.mail.logs)
	mbPath := g.mail.mailbotPath
	if mbPath == "" {
		mbPath = filepath.Join(home, "mailbot.json")
	}
	bin := g.mail.binary
	if bin == "" {
		if resolved, err := ResolveMMXBinary(mc.Binary); err == nil {
			bin = resolved
		}
	}
	return MailStatus{
		Enabled:     mc.Enabled,
		Running:     g.mail.running,
		PID:         g.mail.pid,
		Binary:      bin,
		Home:        home,
		MailbotPath: mbPath,
		StartedAt:   g.mail.startedAt,
		Restarts:    g.mail.restarts,
		LastError:   g.mail.lastError,
		Logs:        logs,
	}
}

// selectableMailModels returns all unique model IDs and aliases currently available through this gateway.
func (g *Gateway) selectableMailModels(ctx context.Context) []string {
	seen := map[string]bool{}
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name != "" {
			seen[name] = true
		}
	}
	cfg := g.App.Config()
	for alias := range cfg.Aliases {
		add(alias)
	}
	for _, m := range g.App.RegisteredModels() {
		add(m.Name)
	}
	if ins, err := runtime.List(); err == nil {
		for _, in := range ins {
			if in.Alive() {
				add(in.Name)
				for _, s := range in.Serves {
					add(s)
				}
			}
		}
	}
	for _, ep := range g.endpointInstances(ctx) {
		for _, s := range ep.Serves {
			add(s)
		}
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// ---- management API handlers ----

func (g *Gateway) mgmtMailGet(w http.ResponseWriter, r *http.Request) {
	mc := g.App.Config().Mail
	st := g.mailStatusSnapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"config": mc,
		"status": st,
		"agents": ListLocalAgents(st.Home),
		"models": g.selectableMailModels(r.Context()),
	})
}

func (g *Gateway) mgmtMailPut(w http.ResponseWriter, r *http.Request) {
	var mc config.Mail
	if err := decodeBody(r, &mc); err != nil {
		writeErr(w, err)
		return
	}
	res, err := settings.SetMail(mc)
	if err != nil {
		writeErr(w, err)
		return
	}
	_ = g.Reload()
	g.syncMail(true)
	g.admin(r, res.Detail)
	st := g.mailStatusSnapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"config":   g.App.Config().Mail,
		"status":   st,
		"agents":   ListLocalAgents(st.Home),
		"models":   g.selectableMailModels(r.Context()),
		"warnings": res.Warnings,
	})
}

func (g *Gateway) mgmtMailToggle(enable bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mc := g.App.Config().Mail
		mc.Enabled = enable
		res, err := settings.SetMail(mc)
		if err != nil {
			writeErr(w, err)
			return
		}
		_ = g.Reload()
		g.syncMail(enable)
		g.admin(r, res.Detail)
		st := g.mailStatusSnapshot()
		writeJSON(w, http.StatusOK, map[string]any{
			"config": g.App.Config().Mail,
			"status": st,
			"agents": ListLocalAgents(st.Home),
		})
	}
}

func (g *Gateway) mgmtMailRestart(w http.ResponseWriter, r *http.Request) {
	if !g.App.Config().Mail.Enabled {
		apiError(w, http.StatusConflict, "conflict_error", "AMail is not enabled (start it first)")
		return
	}
	g.syncMail(true)
	g.admin(r, "mail: restarted mmx serve")
	st := g.mailStatusSnapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"config": g.App.Config().Mail,
		"status": st,
		"agents": ListLocalAgents(st.Home),
	})
}
