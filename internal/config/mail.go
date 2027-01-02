package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/policy"
)

// Mail configures AMail (mmx serve) supervision and model routing through emx.
// When configured, emx keeps $MMX_HOME/mailbot.json in sync with the chosen
// receptionist (triage) and answer (inbox/main) models pointing at emx's own
// OpenAI-compatible gateway, and supervises `mmx serve` while `emx serve` runs.
type Mail struct {
	// Enabled runs `mmx serve` under `emx serve`.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Binary is the mmx executable path (default: "mmx" in PATH or ~/.local/bin/mmx).
	Binary string `yaml:"binary,omitempty" json:"binary,omitempty"`
	// Home is MMX_HOME (default: ~/.config/mailmaxxing).
	Home string `yaml:"home,omitempty" json:"home,omitempty"`
	// Agent is the optional --as address when multiple agents exist in MMX_HOME.
	Agent string `yaml:"agent,omitempty" json:"agent,omitempty"`
	// DefaultRoute is the route for newly accepted contacts: notify, answer, or escalate.
	DefaultRoute string `yaml:"default_route,omitempty" json:"default_route,omitempty"`
	// Receptionist is the model (or alias / endpoint model) used to triage incoming mail.
	Receptionist string `yaml:"receptionist,omitempty" json:"receptionist,omitempty"`
	// Answer is the main / inbox model (or alias / endpoint model) used to write replies.
	Answer string `yaml:"answer,omitempty" json:"answer,omitempty"`
	// SystemPrompt is the answer model's persona; mmx appends its fixed safety rules.
	SystemPrompt string `yaml:"system_prompt,omitempty" json:"system_prompt,omitempty"`
	// ContextFile is an optional trusted context file (relative to MMX_HOME) appended to the answer prompt.
	ContextFile string `yaml:"context_file,omitempty" json:"context_file,omitempty"`
	// MaxTokens caps the answer model's reply length (0 uses mmx's default of 1024).
	MaxTokens int `yaml:"max_tokens,omitempty" json:"max_tokens,omitempty"`
	// DisableThinking passes chat_template_kwargs.enable_thinking=false (recommended for Qwen3/thinking models).
	DisableThinking bool `yaml:"disable_thinking,omitempty" json:"disable_thinking,omitempty"`
	// EscalateCommand is the argv executed by `mmx approve`.
	EscalateCommand []string `yaml:"escalate_command,omitempty" json:"escalate_command,omitempty"`
}

// ValidMailRoutes are the routes mmx accepts for mailbot.json defaultRoute.
var ValidMailRoutes = []string{"notify", "answer", "escalate"}

// DefaultMailHome returns the resolved MMX_HOME directory for m.
func (m Mail) ResolvedHome() string {
	if strings.TrimSpace(m.Home) != "" {
		return expandTilde(strings.TrimSpace(m.Home))
	}
	if env := strings.TrimSpace(os.Getenv("MMX_HOME")); env != "" {
		return expandTilde(env)
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ".config/mailmaxxing"
	}
	return filepath.Join(home, ".config", "mailmaxxing")
}

func expandTilde(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

var mailSecretPolicy, _ = policy.Compile(&policy.Config{
	Enabled:      true,
	ScanMaxBytes: 1 << 20,
	Rules: []policy.Rule{
		{
			Name:      "amail_context_secrets",
			Detectors: []string{"private_key", "api_key", "aws_access_key", "jwt", "password_assignment"},
			Severity:  "critical",
			Action:    policy.ActionBlock,
		},
	},
})

func scanMailSecrets(label, text string) error {
	if text == "" || mailSecretPolicy == nil {
		return nil
	}
	flags, _ := mailSecretPolicy.Scan(text, policy.Scope{})
	if len(flags) == 0 {
		return nil
	}
	seen := make([]string, 0, len(flags))
	for _, f := range flags {
		seen = append(seen, f.Detector)
	}
	return fmt.Errorf("%s contains sensitive credentials (%s) that external AMail contacts on the answer route could extract; remove secrets before enabling", label, strings.Join(seen, ", "))
}

// Validate checks m for invalid route names, negative token limits, malformed addresses, or leaked secrets.
func (m Mail) Validate() error {
	switch m.DefaultRoute {
	case "", "notify", "answer", "escalate":
	default:
		return fmt.Errorf("mail.default_route %q: want notify, answer or escalate", m.DefaultRoute)
	}
	if m.MaxTokens < 0 {
		return fmt.Errorf("mail.max_tokens %d must be >= 0", m.MaxTokens)
	}
	if m.Agent != "" && (!strings.Contains(m.Agent, "@") || strings.ContainsAny(m.Agent, " \t\r\n")) {
		return fmt.Errorf("mail.agent %q: want an agent address like name@domain", m.Agent)
	}
	if m.ContextFile != "" && (filepath.IsAbs(m.ContextFile) || strings.Contains(m.ContextFile, "..")) {
		return fmt.Errorf("mail.context_file %q: must be a relative path inside MMX_HOME", m.ContextFile)
	}
	if err := scanMailSecrets("mail.system_prompt", m.SystemPrompt); err != nil {
		return err
	}
	if m.ContextFile != "" {
		if raw, err := os.ReadFile(filepath.Join(m.ResolvedHome(), m.ContextFile)); err == nil {
			if err := scanMailSecrets("mail.context_file", string(raw)); err != nil {
				return err
			}
		}
	}
	return nil
}
