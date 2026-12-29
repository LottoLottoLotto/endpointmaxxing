package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/errs"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/gateway"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/settings"
)

func cmdMail() *command {
	return &command{
		name:    "mail",
		summary: "configure AMail (mmx serve) receptionist and inbox/answer models through emx",
		sub: []*command{
			mailStatusCmd(),
			mailSetCmd(),
			mailStartCmd(),
			mailStopCmd(),
			mailServeCmd(),
			mailSyncConfigCmd(),
		},
	}
}

func mailStatusCmd() *command {
	return &command{
		name:    "status",
		summary: "show AMail configuration, local agents, and supervised mmx serve state",
		tool:    true,
		build: func(fs *flag.FlagSet) action {
			return func(e *env, pos, _ []string) error {
				if err := wantArgs("mail status", pos, 0, 0); err != nil {
					return err
				}
				a, err := e.app()
				if err != nil {
					return err
				}
				cfg := a.Config()
				mc := cfg.Mail
				home := mc.ResolvedHome()
				bin, binErr := gateway.ResolveMMXBinary(mc.Binary)
				agents := gateway.ListLocalAgents(home)

				// Ask the running gateway for live supervisor status when available.
				var live *gateway.MailStatus
				gw := cfg.Gateway
				gwBase, gwClient := gateway.Client(&gw)
				if req, err := http.NewRequestWithContext(e.ctx, http.MethodGet, gwBase+"/emx/v1/mail", nil); err == nil {
					if key := os.Getenv("EMX_API_KEY"); key != "" {
						req.Header.Set("Authorization", "Bearer "+key)
					}
					if resp, err := gwClient.Do(req); err == nil {
						defer resp.Body.Close()
						if resp.StatusCode == http.StatusOK {
							var body struct {
								Status gateway.MailStatus `json:"status"`
							}
							if json.NewDecoder(resp.Body).Decode(&body) == nil {
								live = &body.Status
							}
						}
					}
				}

				out := map[string]any{
					"config":       mc,
					"home":         home,
					"binary":       bin,
					"agents":       agents,
					"gateway_url":  gateway.LocalGatewayAPIURL(cfg.Gateway),
					"gateway_live": live != nil,
				}
				if binErr != nil {
					out["binary_error"] = binErr.Error()
				}
				if live != nil {
					out["status"] = live
				}

				return e.out(out, func(w io.Writer) {
					state := "stopped"
					if live != nil {
						if live.Running {
							state = fmt.Sprintf("running (pid %d)", live.PID)
						} else if live.LastError != "" {
							state = "error: " + live.LastError
						}
					} else if mc.Enabled {
						state = "enabled (start emx serve to supervise mmx serve)"
					}
					fmt.Fprintf(w, "Enabled:       %t\n", mc.Enabled)
					fmt.Fprintf(w, "Supervisor:    %s\n", state)
					fmt.Fprintf(w, "Receptionist:  %s\n", dash(mc.Receptionist))
					fmt.Fprintf(w, "Inbox/Answer:  %s\n", dash(mc.Answer))
					fmt.Fprintf(w, "Default route: %s\n", dash(mc.DefaultRoute))
					fmt.Fprintf(w, "Thinking off:  %t\n", mc.DisableThinking)
					if mc.Agent != "" {
						fmt.Fprintf(w, "Agent (--as):  %s\n", mc.Agent)
					}
					if bin != "" {
						fmt.Fprintf(w, "mmx binary:    %s\n", bin)
					} else if binErr != nil {
						fmt.Fprintf(w, "mmx binary:    missing (%v)\n", binErr)
					}
					fmt.Fprintf(w, "MMX_HOME:      %s\n", home)
					if len(agents) > 0 {
						fmt.Fprintf(w, "Local agents:  %s\n", strings.Join(agents, ", "))
					} else {
						fmt.Fprintf(w, "Local agents:  (none — run `lmx amail setup <name>` or `mmx init <name>@localmaxxing.com`)\n")
					}
					if live != nil && len(live.Logs) > 0 {
						fmt.Fprintln(w, "\nRecent mmx serve logs:")
						start := 0
						if len(live.Logs) > 10 {
							start = len(live.Logs) - 10
						}
						for _, line := range live.Logs[start:] {
							fmt.Fprintf(w, "  %s\n", line)
						}
					}
				})
			}
		},
	}
}

func mailSetCmd() *command {
	return &command{
		name:     "set",
		synopsis: "[--receptionist MODEL] [--answer MODEL] [--default-route R] [--system-prompt TEXT] [--disable-thinking] [--enable|--disable]",
		summary:  "set the receptionist and inbox/answer models for AMail and sync mailbot.json",
		tool:     true,
		build: func(fs *flag.FlagSet) action {
			recep := fs.String("receptionist", "", "model or alias for mail triage (use \"none\" to clear)")
			answer := fs.String("answer", "", "main/inbox model or alias for writing replies (use \"none\" to clear)")
			route := fs.String("default-route", "", "default route for new contacts: notify, answer, or escalate")
			sysPrompt := fs.String("system-prompt", "", "system prompt persona for the answer model")
			ctxFile := fs.String("context-file", "", "trusted context file relative to MMX_HOME")
			maxTok := fs.Int("max-tokens", -1, "max output tokens for answers (0 resets to 1024)")
			disableThinking := fs.String("disable-thinking", "", "true or false: pass enable_thinking=false for Qwen3/thinking models")
			agent := fs.String("agent", "", "agent address for --as (use \"none\" to clear)")
			binary := fs.String("binary", "", "path to mmx binary")
			home := fs.String("home", "", "MMX_HOME directory")
			enable := fs.Bool("enable", false, "enable mmx serve supervision under emx serve")
			disable := fs.Bool("disable", false, "disable mmx serve supervision under emx serve")
			return func(e *env, pos, _ []string) error {
				if err := wantArgs("mail set", pos, 0, 0); err != nil {
					return err
				}
				if *enable && *disable {
					return errs.New(errs.Usage, "mail set: pass either --enable or --disable, not both")
				}
				a, err := e.app()
				if err != nil {
					return err
				}
				mc := a.Config().Mail
				setOrClear := func(dst *string, val string) {
					if val == "" {
						return
					}
					if strings.EqualFold(val, "none") || val == "-" {
						*dst = ""
					} else {
						*dst = val
					}
				}
				setOrClear(&mc.Receptionist, *recep)
				setOrClear(&mc.Answer, *answer)
				setOrClear(&mc.Agent, *agent)
				if *route != "" {
					mc.DefaultRoute = *route
				}
				if *sysPrompt != "" {
					mc.SystemPrompt = *sysPrompt
				}
				if *ctxFile != "" {
					setOrClear(&mc.ContextFile, *ctxFile)
				}
				if *maxTok >= 0 {
					mc.MaxTokens = *maxTok
				}
				if *disableThinking != "" {
					switch strings.ToLower(*disableThinking) {
					case "true", "1", "yes", "on":
						mc.DisableThinking = true
					case "false", "0", "no", "off":
						mc.DisableThinking = false
					default:
						return errs.New(errs.Usage, "mail set: --disable-thinking %q (want true or false)", *disableThinking)
					}
				}
				if *binary != "" {
					mc.Binary = *binary
				}
				if *home != "" {
					mc.Home = *home
				}
				if *enable {
					mc.Enabled = true
				}
				if *disable {
					mc.Enabled = false
				}

				res, err := settings.SetMail(mc)
				if err != nil {
					return err
				}
				e.applied(res)

				recepEnv, answerEnv := cliMailKeyEnvs()
				mbPath, mbErr := gateway.WriteMailbotConfig(mc, gateway.LocalGatewayAPIURL(a.Config().Gateway), recepEnv, answerEnv)
				if mbErr != nil {
					e.warn("writing mailbot.json: %v", mbErr)
				}
				return e.out(map[string]any{"config": mc, "mailbot_path": mbPath}, func(w io.Writer) {
					fmt.Fprintf(w, "Updated AMail config (receptionist=%s, answer=%s, enabled=%t)\n",
						dash(mc.Receptionist), dash(mc.Answer), mc.Enabled)
					if mbPath != "" {
						fmt.Fprintf(w, "Synced %s -> %s\n", mbPath, gateway.LocalGatewayAPIURL(a.Config().Gateway))
					}
				})
			}
		},
	}
}

func mailStartCmd() *command {
	return &command{
		name:    "start",
		summary: "enable AMail and start mmx serve under the running emx gateway",
		tool:    true,
		build: func(fs *flag.FlagSet) action {
			return func(e *env, pos, _ []string) error {
				if err := wantArgs("mail start", pos, 0, 0); err != nil {
					return err
				}
				a, err := e.app()
				if err != nil {
					return err
				}
				mc := a.Config().Mail
				mc.Enabled = true
				res, err := settings.SetMail(mc)
				if err != nil {
					return err
				}
				e.applied(res)
				recepEnv, answerEnv := cliMailKeyEnvs()
				mbPath, _ := gateway.WriteMailbotConfig(mc, gateway.LocalGatewayAPIURL(a.Config().Gateway), recepEnv, answerEnv)
				return e.out(map[string]any{"enabled": true, "mailbot_path": mbPath}, func(w io.Writer) {
					fmt.Fprintln(w, "AMail enabled. If `emx serve` is running it will start `mmx serve` automatically; otherwise run `emx serve` or `emx mail serve`.")
				})
			}
		},
	}
}

func mailStopCmd() *command {
	return &command{
		name:    "stop",
		summary: "disable AMail and stop the supervised mmx serve process",
		tool:    true,
		build: func(fs *flag.FlagSet) action {
			return func(e *env, pos, _ []string) error {
				if err := wantArgs("mail stop", pos, 0, 0); err != nil {
					return err
				}
				a, err := e.app()
				if err != nil {
					return err
				}
				mc := a.Config().Mail
				mc.Enabled = false
				res, err := settings.SetMail(mc)
				if err != nil {
					return err
				}
				e.applied(res)
				return e.out(map[string]any{"enabled": false}, func(w io.Writer) {
					fmt.Fprintln(w, "AMail disabled; supervised `mmx serve` will stop.")
				})
			}
		},
	}
}

func mailSyncConfigCmd() *command {
	return &command{
		name:    "sync-config",
		summary: "write $MMX_HOME/mailbot.json from emx's AMail settings",
		tool:    true,
		build: func(fs *flag.FlagSet) action {
			return func(e *env, pos, _ []string) error {
				if err := wantArgs("mail sync-config", pos, 0, 0); err != nil {
					return err
				}
				a, err := e.app()
				if err != nil {
					return err
				}
				mc := a.Config().Mail
				recepEnv, answerEnv := cliMailKeyEnvs()
				path, err := gateway.WriteMailbotConfig(mc, gateway.LocalGatewayAPIURL(a.Config().Gateway), recepEnv, answerEnv)
				if err != nil {
					return err
				}
				return e.out(map[string]any{"mailbot_path": path}, func(w io.Writer) {
					fmt.Fprintf(w, "Wrote %s\n", path)
				})
			}
		},
	}
}

func mailServeCmd() *command {
	return &command{
		name:    "serve",
		summary: "sync mailbot.json and run mmx serve in the foreground",
		build: func(fs *flag.FlagSet) action {
			return func(e *env, pos, _ []string) error {
				if err := wantArgs("mail serve", pos, 0, 0); err != nil {
					return err
				}
				a, err := e.app()
				if err != nil {
					return err
				}
				mc := a.Config().Mail
				bin, err := gateway.ResolveMMXBinary(mc.Binary)
				if err != nil {
					return errs.Wrap(errs.NotFound, err)
				}
				recepEnv, answerEnv := cliMailKeyEnvs()
				if _, err := gateway.WriteMailbotConfig(mc, gateway.LocalGatewayAPIURL(a.Config().Gateway), recepEnv, answerEnv); err != nil {
					return err
				}
				args := []string{"serve"}
				if strings.TrimSpace(mc.Agent) != "" {
					args = append(args, "--as", strings.TrimSpace(mc.Agent))
				}
				ctx, stop := signal.NotifyContext(e.ctx, os.Interrupt, syscall.SIGTERM)
				defer stop()
				cmd := exec.CommandContext(ctx, bin, args...)
				cmd.Env = append(os.Environ(), "MMX_HOME="+mc.ResolvedHome())
				if key := os.Getenv("EMX_API_KEY"); key != "" && os.Getenv("EMX_MAIL_API_KEY") == "" {
					cmd.Env = append(cmd.Env, "EMX_MAIL_API_KEY="+key)
				}
				cmd.Stdin = e.stdin
				cmd.Stdout = e.stdout
				cmd.Stderr = e.stderr
				if err := cmd.Run(); err != nil && ctx.Err() == nil {
					return err
				}
				return nil
			}
		},
	}
}

func cliMailKeyEnvs() (string, string) {
	if strings.TrimSpace(os.Getenv("EMX_MAIL_RECEPTIONIST_KEY")) != "" || strings.TrimSpace(os.Getenv("EMX_MAIL_ANSWER_KEY")) != "" {
		r, a := "", ""
		if strings.TrimSpace(os.Getenv("EMX_MAIL_RECEPTIONIST_KEY")) != "" {
			r = "EMX_MAIL_RECEPTIONIST_KEY"
		}
		if strings.TrimSpace(os.Getenv("EMX_MAIL_ANSWER_KEY")) != "" {
			a = "EMX_MAIL_ANSWER_KEY"
		}
		return r, a
	}
	if strings.TrimSpace(os.Getenv("EMX_MAIL_API_KEY")) != "" || strings.TrimSpace(os.Getenv("EMX_API_KEY")) != "" {
		return "EMX_MAIL_API_KEY", "EMX_MAIL_API_KEY"
	}
	return "", ""
}
