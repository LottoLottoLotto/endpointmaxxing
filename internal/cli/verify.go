package cli

import (
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strings"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/errs"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/runtime"
	"github.com/LottoLottoLotto/endpointmaxxing/internal/verify"
)

type verifyOutput struct {
	Model     string                     `json:"model"`
	Verdict   string                     `json:"verdict"`
	Targets   []verify.EndpointSnapshot  `json:"targets"`
	Pairs     []verify.PairReport        `json:"pairs,omitempty"`
}

func cmdVerify() *command {
	return &command{
		name:     "verify",
		synopsis: "<model> [--url <base-url>] [--compare-url <url2>] [--compare-model <m2>]",
		summary:  "statistically verify endpoint weights, cache parity, and mesh replica equivalence (VerifyMaxxing)",
		tool:     true,
		build: func(fs *flag.FlagSet) action {
			var (
				baseURL      string
				compareURL   string
				compareModel string
				method       string
				samples      int
				quick        bool
				maxScore     float64
				maxDiverged  float64
				alpha        float64
				keyEnv       string
			)
			fs.StringVar(&baseURL, "url", "", "primary OpenAI-compatible base URL (default: running local/mesh replicas)")
			fs.StringVar(&compareURL, "compare-url", "", "optional second base URL to compare against")
			fs.StringVar(&compareModel, "compare-model", "", "optional second model ID (defaults to <model>)")
			fs.StringVar(&method, "method", "auto", "verification method: auto, logprobs, or sample")
			fs.IntVar(&samples, "samples", 20, "samples per probe in sample mode (sequentially early-stops when different)")
			fs.BoolVar(&quick, "quick", false, "fast 4-probe logprob / 8-probe sample check")
			fs.Float64Var(&maxScore, "max-score", verify.DefaultMaxScore, "max mean |Δlogprob| for identical weights")
			fs.Float64Var(&maxDiverged, "max-diverged", verify.DefaultMaxDiverged, "max diverged prompt fraction for identical weights")
			fs.Float64Var(&alpha, "alpha", verify.DefaultAlpha, "permutation test significance threshold")
			fs.StringVar(&keyEnv, "key-env", "OPENAI_API_KEY", "environment variable holding optional bearer API key")

			return func(e *env, pos, _ []string) error {
				if err := wantArgs("verify", pos, 1, 1); err != nil {
					return err
				}
				model := pos[0]
				if method != "auto" && method != "logprobs" && method != "sample" {
					return errs.New(errs.Usage, "--method must be auto, logprobs, or sample")
				}
				apiKey := os.Getenv(keyEnv)
				var targets []verify.Target

				if baseURL != "" {
					targets = append(targets, verify.Target{
						Label:   fmt.Sprintf("%s @ %s", model, baseURL),
						BaseURL: baseURL,
						Model:   model,
						APIKey:  apiKey,
					})
				} else {
					// Discover running local instances + configured mesh peers
					ins, _ := runtime.List()
					for _, in := range ins {
						if in.Alive() && in.Name == model && in.BaseURL != "" {
							targets = append(targets, verify.Target{
								Label:   fmt.Sprintf("local:%s (%s)", in.ID, in.Engine),
								BaseURL: in.BaseURL,
								Model:   model,
								APIKey:  apiKey,
							})
						}
					}
					if a, err := e.app(); err == nil {
						cfg := a.Config()
						if len(targets) == 0 {
							port := 7777
							if cfg.Gateway.Port > 0 {
								port = cfg.Gateway.Port
							}
							gwURL := fmt.Sprintf("http://127.0.0.1:%d/v1", port)
							targets = append(targets, verify.Target{
								Label:   fmt.Sprintf("gateway:%s", model),
								BaseURL: gwURL,
								Model:   model,
								APIKey:  apiKey,
							})
						}
						if cfg.Mesh.Enabled() && compareURL == "" {
							for _, p := range cfg.Mesh.Peers {
								targets = append(targets, verify.Target{
									Label:   fmt.Sprintf("mesh:%s (%s)", p.Name, p.URL),
									BaseURL: strings.TrimRight(p.URL, "/") + "/v1",
									Model:   model,
									APIKey:  apiKey,
								})
							}
						}
					}
				}

				if compareURL != "" || compareModel != "" {
					u2 := compareURL
					if u2 == "" && len(targets) > 0 {
						u2 = targets[0].BaseURL
					}
					m2 := compareModel
					if m2 == "" {
						m2 = model
					}
					targets = append(targets, verify.Target{
						Label:   fmt.Sprintf("%s @ %s", m2, u2),
						BaseURL: u2,
						Model:   m2,
						APIKey:  apiKey,
					})
				}

				if len(targets) == 0 {
					return errs.New(errs.NotFound, "no running endpoint found for %q; pass --url <base-url>", model)
				}

				th := verify.Thresholds{
					MaxScore:    maxScore,
					MaxDiverged: maxDiverged,
					NearTieNats: verify.NearTieNats,
				}
				var snaps []verify.EndpointSnapshot
				for idx, t := range targets {
					e.progress("probing %s ...", t.Label)
					var ref *verify.EndpointSnapshot
					if idx > 0 {
						ref = &snaps[0]
					}
					effMethod := method
					if idx > 0 && method == "auto" && snaps[0].Method != "" {
						effMethod = snaps[0].Method
					}
					snap, err := verify.TakeSnapshot(e.ctx, t, verify.ProbeOptions{
						Method:     effMethod,
						Quick:      quick,
						Samples:    samples,
						Alpha:      alpha,
						Thresholds: th,
						Reference:  ref,
					})
					if err != nil {
						// Skip unreachable auto-discovered mesh peers when not explicitly passed via --compare-url
						if idx > 0 && compareURL == "" && strings.HasPrefix(t.Label, "mesh:") {
							e.warn("skipping unreachable %s: %v", t.Label, err)
							continue
						}
						return errs.New(errs.EngineFailed, "%v", err)
					}
					snaps = append(snaps, *snap)
				}

				out := verifyOutput{
					Model:   model,
					Verdict: "same",
					Targets: snaps,
				}
				if len(snaps) == 1 {
					if sc := snaps[0].SelfConsistency; sc != nil && sc.Verdict != "" {
						out.Verdict = sc.Verdict
					}
				} else {
					for i := 1; i < len(snaps); i++ {
						pr := verify.CompareEndpointSnapshots(&snaps[0], &snaps[i], th, alpha)
						out.Pairs = append(out.Pairs, pr)
						if pr.Verdict == "different" {
							out.Verdict = "different"
						} else if pr.Verdict == "inconclusive" && out.Verdict == "same" {
							out.Verdict = "inconclusive"
						}
					}
				}

				if err := e.out(out, func(w io.Writer) {
					fmt.Fprintf(w, "VerifyMaxxing report for %s: %s\n", model, strings.ToUpper(out.Verdict))
					for _, s := range out.Targets {
						fp := "-"
						if len(s.SystemFingerprints) > 0 {
							fp = strings.Join(s.SystemFingerprints, ",")
						}
						extra := ""
						if s.SelfConsistency != nil && s.SelfConsistency.Score != nil {
							df := 0.0
							if s.SelfConsistency.DivergedFraction != nil {
								df = *s.SelfConsistency.DivergedFraction * 100
							}
							extra = fmt.Sprintf(" | cache-parity |Δlp|=%.3f div=%.0f%%", *s.SelfConsistency.Score, df)
						}
						if s.EarlyStoppedAt > 0 {
							extra += fmt.Sprintf(" | early-stopped at %d samples/probe", s.EarlyStoppedAt)
						}
						fmt.Fprintf(w, "  target: %s [method=%s fp=%s%s]\n", s.Target.Label, s.Method, fp, extra)
					}
					for _, p := range out.Pairs {
						fmt.Fprintf(w, "\n  %s  vs  %s -> %s (input=%s)\n", p.A.Label, p.B.Label, strings.ToUpper(p.Verdict), p.Input.Kind)
						if p.Logprobs != nil {
							sc := math.NaN()
							if p.Logprobs.Score != nil {
								sc = *p.Logprobs.Score
							}
							df := 0.0
							if p.Logprobs.DivergedFraction != nil {
								df = *p.Logprobs.DivergedFraction * 100
							}
							fmt.Fprintf(w, "    logprobs: %d prompts, mean |Δlogprob|=%.3f (<=%.2f), diverged=%.0f%% (<=%.0f%%), near-ties=%d\n",
								p.Logprobs.Compared, sc, p.Logprobs.Thresholds.MaxScore, df, p.Logprobs.Thresholds.MaxDiverged*100, p.Logprobs.NearTies)
						}
						if p.Sampling != nil && p.Sampling.Statistic != nil && p.Sampling.PValue != nil {
							exp := 0.0
							if p.Sampling.ExpectedIfSame != nil {
								exp = *p.Sampling.ExpectedIfSame
							}
							fmt.Fprintf(w, "    sampling: %d prompts (%d informative), mean TVD=%.3f (null=%.3f), p=%.4g (alpha=%.4g)\n",
								p.Sampling.Compared, p.Sampling.Informative, *p.Sampling.Statistic, exp, *p.Sampling.PValue, p.Sampling.Alpha)
						}
					}
				}); err != nil {
					return err
				}
				if out.Verdict == "different" {
					return errs.New(errs.Conflict, "endpoint verification failed: behavioral difference detected")
				}
				return nil
			}
		},
	}
}
