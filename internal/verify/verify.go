// Package verify implements VerifyMaxxing (vmx) statistical behavioral
// fingerprinting and equivalence testing for inference endpoints:
//   - Two-ask cache-aware greedy logprob comparison with symmetric near-tie
//     tolerance (NEAR_TIE_NATS = 0.50, maxScore = 0.35, maxDiverged = 0.25).
//   - Causal input-token confounding classification (same, prefix, varies, unknown).
//   - Calibration-free stratified permutation testing on Total Variation Distance
//     over anchored-invention sampling probes, with sequential alpha-spending
//     early stopping.
//   - Fast 1-probe Golden Drift Canary for silent accelerator SRAM/DRAM corruption.
package verify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	ComparedTokens      = 32
	TopLogprobs         = 5
	NearTieNats         = 0.50
	MinComparedPrompts  = 3
	MaxMissingLogprobs  = 2
	DefaultMaxScore     = 0.35
	DefaultMaxDiverged  = 0.25
	DefaultAlpha        = 0.001
	DefaultPermutations = 5000
	MinSamples          = 10
)

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// BuiltinLogprobProbes matches VerifyMaxxing's verifymaxxing-v2 logprob probe set.
var BuiltinLogprobProbes = [][]Message{
	{{Role: "user", Content: "Explain in three sentences how a lighthouse helps ships at night."}},
	{{Role: "user", Content: "Write a short paragraph describing a rainy street market in the early morning."}},
	{{Role: "user", Content: "List four differences between a bicycle and a motorcycle, one per line."}},
	{{Role: "user", Content: "Describe step by step how to brew a cup of black tea."}},
	{{Role: "user", Content: "Summarise the plot of a story about a clockmaker who loses his favourite tool. Use three sentences."}},
	{{Role: "user", Content: "Explain why the sky looks red at sunset, in plain language."}},
	{{Role: "user", Content: "Write a polite two-sentence email declining a meeting on Thursday afternoon."}},
	{{Role: "user", Content: "What is 17 times 23? Show the working in two short steps."}},
	{
		{Role: "system", Content: "You are a concise assistant for a hardware shop."},
		{Role: "user", Content: "Which is better for hanging a heavy mirror on a brick wall, a nail or a wall plug with a screw, and why?"},
	},
	{
		{Role: "user", Content: "I am planning a small vegetable garden."},
		{Role: "assistant", Content: "Good idea. How much sun does the spot get, and what would you like to grow?"},
		{Role: "user", Content: "About six hours of sun. Tomatoes and lettuce. What should I do first?"},
	},
}

// BuiltinSamplingProbes matches VerifyMaxxing's verifymaxxing-v2 anchored-invention probe set.
var BuiltinSamplingProbes = [][]Message{
	{{Role: "user", Content: "Invent a first name for a character in a novel. Reply with only the name."}},
	{{Role: "user", Content: "Invent a name for a small fishing village. Reply with only the name."}},
	{{Role: "user", Content: "Invent a name for a pet dragon. Reply with only the name."}},
	{{Role: "user", Content: "Invent a two-word name for a rock band. Reply with only the name."}},
	{{Role: "user", Content: "Invent a name for a coffee shop. Reply with only the name."}},
	{{Role: "user", Content: "Invent a surname for a detective in a crime novel. Reply with only the surname."}},
	{{Role: "user", Content: "Give a two-word title for a mystery novel. Reply with only the title."}},
	{{Role: "user", Content: "Name one city anywhere in the world. Reply with only its name."}},
	{{Role: "user", Content: "Pick a whole number from 1 to 50. Reply with only the number."}},
	{{Role: "user", Content: "Pick a whole number from 1 to 1000. Reply with only the number."}},
	{{Role: "user", Content: "Name a minor character from any well-known novel. Reply with only the name."}},
	{{Role: "user", Content: "Suggest a name for a black cat. Reply with only the name."}},
	{{Role: "user", Content: "Reply with a random three-letter string of lowercase letters and nothing else."}},
	{{Role: "user", Content: "Name a dish you might cook for dinner. Reply with only its name."}},
	{{Role: "user", Content: "Reply with one random English word and nothing else."}},
	{{Role: "user", Content: "Name one animal. Reply with only its name."}},
}

type TokenLogprob struct {
	Token   string  `json:"token"`
	Logprob float64 `json:"logprob"`
}

type AnswerToken struct {
	Token   string         `json:"token"`
	Logprob float64        `json:"logprob"`
	Top     []TokenLogprob `json:"top"`
}

type LogprobAnswer struct {
	Tokens []AnswerToken `json:"tokens"`
}

type Thresholds struct {
	MaxScore    float64 `json:"max_score"`
	MaxDiverged float64 `json:"max_diverged"`
	NearTieNats float64 `json:"near_tie_nats"`
}

func DefaultThresholds() Thresholds {
	return Thresholds{MaxScore: DefaultMaxScore, MaxDiverged: DefaultMaxDiverged, NearTieNats: NearTieNats}
}

var controlTokenRe = regexp.MustCompile(`^\s*(<\|[^<>]*\|>|<\/?think>)\s*$`)

func textTokens(a *LogprobAnswer) []AnswerToken {
	if a == nil {
		return nil
	}
	out := make([]AnswerToken, 0, len(a.Tokens))
	for _, t := range a.Tokens {
		if strings.TrimSpace(t.Token) == "" || controlTokenRe.MatchString(t.Token) {
			continue
		}
		out = append(out, t)
	}
	return out
}

type AnswerComparison struct {
	MeanDelta       *float64 `json:"mean_delta"`
	Diverged        bool     `json:"diverged"`
	NearTie         bool     `json:"near_tie"`
	FirstDifference *int     `json:"first_difference"`
}

func meanSlice(xs []float64) *float64 {
	if len(xs) == 0 {
		return nil
	}
	var sum float64
	for _, x := range xs {
		sum += x
	}
	v := sum / float64(len(xs))
	return &v
}

// CompareAnswers walks two greedy logprob answers token-by-token with symmetric near-tie tolerance.
func CompareAnswers(a, b *LogprobAnswer, nearTieNats float64) AnswerComparison {
	if nearTieNats <= 0 {
		nearTieNats = NearTieNats
	}
	ta, tb := textTokens(a), textTokens(b)
	n := min(len(ta), len(tb))
	var posDeltas []float64
	for i := 0; i < n; i++ {
		tokA, tokB := ta[i], tb[i]
		topA := make(map[string]float64, len(tokA.Top)+1)
		for _, x := range tokA.Top {
			if _, ok := topA[x.Token]; !ok {
				topA[x.Token] = x.Logprob
			}
		}
		if _, ok := topA[tokA.Token]; !ok {
			topA[tokA.Token] = tokA.Logprob
		}
		topB := make(map[string]float64, len(tokB.Top)+1)
		for _, x := range tokB.Top {
			if _, ok := topB[x.Token]; !ok {
				topB[x.Token] = x.Logprob
			}
		}
		if _, ok := topB[tokB.Token]; !ok {
			topB[tokB.Token] = tokB.Logprob
		}
		if tokA.Token != tokB.Token {
			aInB, ok1 := topB[tokA.Token]
			bInA, ok2 := topA[tokB.Token]
			nearTie := ok1 && ok2 &&
				math.Abs(tokB.Logprob-aInB) <= nearTieNats &&
				math.Abs(tokA.Logprob-bInA) <= nearTieNats
			idx := i
			return AnswerComparison{
				MeanDelta:       meanSlice(posDeltas),
				Diverged:        !nearTie,
				NearTie:         nearTie,
				FirstDifference: &idx,
			}
		}
		var shared []float64
		for tok, lpA := range topA {
			if lpB, ok := topB[tok]; ok {
				shared = append(shared, math.Abs(lpA-lpB))
			}
		}
		if m := meanSlice(shared); m != nil {
			posDeltas = append(posDeltas, *m)
		}
	}
	var firstDiff *int
	if len(ta) != len(tb) {
		idx := n
		firstDiff = &idx
	}
	return AnswerComparison{MeanDelta: meanSlice(posDeltas), Diverged: false, FirstDifference: firstDiff}
}

func closer(x, y AnswerComparison) AnswerComparison {
	if x.Diverged != y.Diverged {
		if x.Diverged {
			return y
		}
		return x
	}
	vx, vy := math.Inf(1), math.Inf(1)
	if x.MeanDelta != nil {
		vx = *x.MeanDelta
	}
	if y.MeanDelta != nil {
		vy = *y.MeanDelta
	}
	if vx <= vy {
		return x
	}
	return y
}

type LogprobComparison struct {
	Compared         int        `json:"compared"`
	Score            *float64   `json:"score"`
	DivergedFraction *float64   `json:"diverged_fraction"`
	NearTies         int        `json:"near_ties"`
	Agree            *bool      `json:"agree"`
	Verdict          string     `json:"verdict"`
	Thresholds       Thresholds `json:"thresholds"`
}

// CompareLogprobAsks compares two endpoints' multi-ask (fresh + cached) logprob answers.
func CompareLogprobAsks(a, b [][]*LogprobAnswer, th Thresholds, minPrompts int) LogprobComparison {
	if minPrompts <= 0 {
		minPrompts = MinComparedPrompts
	}
	var deltas []float64
	compared, diverged, nearTies := 0, 0, 0
	n := min(len(a), len(b))
	for i := 0; i < n; i++ {
		var best *AnswerComparison
		for _, ansA := range a[i] {
			if ansA == nil {
				continue
			}
			for _, ansB := range b[i] {
				if ansB == nil {
					continue
				}
				c := CompareAnswers(ansA, ansB, th.NearTieNats)
				if best == nil {
					best = &c
				} else {
					cl := closer(*best, c)
					best = &cl
				}
			}
		}
		if best == nil {
			continue
		}
		compared++
		if best.MeanDelta != nil {
			deltas = append(deltas, *best.MeanDelta)
		}
		if best.Diverged {
			diverged++
		}
		if best.NearTie {
			nearTies++
		}
	}
	score := meanSlice(deltas)
	var divFrac *float64
	if compared > 0 {
		df := float64(diverged) / float64(compared)
		divFrac = &df
	}
	var agree *bool
	verdict := "inconclusive"
	if compared >= minPrompts && divFrac != nil {
		ok := *divFrac <= th.MaxDiverged && (score == nil || *score <= th.MaxScore)
		agree = &ok
		if ok {
			verdict = "same"
		} else {
			verdict = "different"
		}
	}
	return LogprobComparison{
		Compared:         compared,
		Score:            score,
		DivergedFraction: divFrac,
		NearTies:         nearTies,
		Agree:            agree,
		Verdict:          verdict,
		Thresholds:       th,
	}
}

// ---- Sampling TVD permutation test ----

var (
	wsCollapseRe = regexp.MustCompile(`\s+`)
	trimLeadRe   = regexp.MustCompile(`^[\s"'` + "`" + `*_(\[{]+`)
	trimTrailRe  = regexp.MustCompile(`[\s"'` + "`" + `*_)\]}.,!?;:]+$`)
)

func NormalizeAnswer(text string) string {
	var line string
	for _, raw := range strings.Split(text, "\n") {
		if t := strings.TrimSpace(raw); t != "" {
			line = t
			break
		}
	}
	line = strings.ToLower(line)
	line = wsCollapseRe.ReplaceAllString(line, " ")
	line = trimLeadRe.ReplaceAllString(line, "")
	line = trimTrailRe.ReplaceAllString(line, "")
	if len(line) > 80 {
		line = line[:80]
	}
	return line
}

func TotalVariation(a, b []string) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	ca := make(map[string]int, len(a))
	for _, s := range a {
		ca[s]++
	}
	cb := make(map[string]int, len(b))
	for _, s := range b {
		cb[s]++
	}
	var sum float64
	la, lb := float64(len(a)), float64(len(b))
	for k, na := range ca {
		sum += math.Abs(float64(na)/la - float64(cb[k])/lb)
	}
	for k, nb := range cb {
		if _, ok := ca[k]; !ok {
			sum += float64(nb) / lb
		}
	}
	return sum / 2
}

// mulberry32 matches VerifyMaxxing's deterministic PRNG bit-for-bit.
func mulberry32(seed uint32) func() float64 {
	state := seed
	return func() float64 {
		state += 0x6d2b79f5
		t := state
		t = (t ^ (t >> 15)) * (t | 1)
		t ^= t + ((t ^ (t >> 7)) * (t | 61))
		return float64(t^(t>>14)) / 4294967296.0
	}
}

func shuffleStrings(xs []string, rnd func() float64) {
	for i := len(xs) - 1; i > 0; i-- {
		j := int(math.Floor(rnd() * float64(i+1)))
		xs[i], xs[j] = xs[j], xs[i]
	}
}

type SamplingComparison struct {
	Compared       int      `json:"compared"`
	Informative    int      `json:"informative"`
	Statistic      *float64 `json:"statistic"`
	ExpectedIfSame *float64 `json:"expected_if_same"`
	PValue         *float64 `json:"p_value"`
	Alpha          float64  `json:"alpha"`
	Verdict        string   `json:"verdict"`
	EarlyStoppedAt int      `json:"early_stopped_at,omitempty"`
}

func CompareSamples(a, b [][]string, permutations int, seed uint32, alpha float64) SamplingComparison {
	if permutations <= 0 {
		permutations = DefaultPermutations
	}
	if alpha <= 0 {
		alpha = DefaultAlpha
	}
	rnd := mulberry32(seed)
	type pair struct {
		a, b []string
	}
	var pairs []pair
	for i := 0; i < min(len(a), len(b)); i++ {
		if len(a[i]) >= MinSamples && len(b[i]) >= MinSamples {
			pairs = append(pairs, pair{a: a[i], b: b[i]})
		}
	}
	if len(pairs) == 0 {
		return SamplingComparison{Alpha: alpha, Verdict: "inconclusive"}
	}
	var statSum float64
	pooled := make([][]string, len(pairs))
	informative := 0
	for i, p := range pairs {
		statSum += TotalVariation(p.a, p.b)
		pool := make([]string, 0, len(p.a)+len(p.b))
		pool = append(pool, p.a...)
		pool = append(pool, p.b...)
		pooled[i] = pool
		uniq := make(map[string]struct{}, len(pool))
		for _, s := range pool {
			uniq[s] = struct{}{}
		}
		if len(uniq) > 1 && len(uniq) < len(pool) {
			informative++
		}
	}
	stat := statSum / float64(len(pairs))
	atLeast := 0
	var total float64
	for r := 0; r < permutations; r++ {
		var sum float64
		for i, pool := range pooled {
			shuffleStrings(pool, rnd)
			split := len(pairs[i].a)
			sum += TotalVariation(pool[:split], pool[split:])
		}
		sh := sum / float64(len(pairs))
		total += sh
		if sh >= stat-1e-12 {
			atLeast++
		}
	}
	exp := total / float64(permutations)
	pv := float64(atLeast+1) / float64(permutations+1)
	verdict := "same"
	if pv <= alpha {
		verdict = "different"
	}
	return SamplingComparison{
		Compared:       len(pairs),
		Informative:    informative,
		Statistic:      &stat,
		ExpectedIfSame: &exp,
		PValue:         &pv,
		Alpha:          alpha,
		Verdict:        verdict,
	}
}

// ---- Input prompt-token confounding classifier ----

type InputComparison struct {
	Kind      string `json:"kind"` // "same", "prefix", "varies", "unknown"
	Compared  int    `json:"compared"`
	Differing int    `json:"differing"`
	Offset    *int   `json:"offset,omitempty"`
}

func CompareInput(tokensA, tokensB []*int) InputComparison {
	var deltas []int
	for i := 0; i < min(len(tokensA), len(tokensB)); i++ {
		if tokensA[i] != nil && tokensB[i] != nil {
			deltas = append(deltas, *tokensB[i]-*tokensA[i])
		}
	}
	if len(deltas) == 0 {
		return InputComparison{Kind: "unknown"}
	}
	differing := 0
	first := deltas[0]
	constant := true
	for _, d := range deltas {
		if d != 0 {
			differing++
		}
		if d != first {
			constant = false
		}
	}
	if differing == 0 {
		zero := 0
		return InputComparison{Kind: "same", Compared: len(deltas), Differing: 0, Offset: &zero}
	}
	if constant {
		off := first
		return InputComparison{Kind: "prefix", Compared: len(deltas), Differing: differing, Offset: &off}
	}
	return InputComparison{Kind: "varies", Compared: len(deltas), Differing: differing}
}

// ---- Live HTTP probing & snapshots ----

type Target struct {
	Label   string `json:"label"`
	BaseURL string `json:"base_url"`
	Model   string `json:"model"`
	APIKey  string `json:"-"`
}

type EndpointSnapshot struct {
	Target             Target             `json:"target"`
	Method             string             `json:"method"`
	ReportedModels     []string           `json:"reported_models,omitempty"`
	SystemFingerprints []string           `json:"system_fingerprints,omitempty"`
	LogprobAsks        [][]*LogprobAnswer `json:"logprob_asks,omitempty"`
	PromptTokens       []*int             `json:"prompt_tokens,omitempty"`
	SampledAnswers     [][]string         `json:"sampled_answers,omitempty"`
	SelfConsistency    *LogprobComparison `json:"self_consistency,omitempty"`
	EarlyStoppedAt     int                `json:"early_stopped_at,omitempty"`
}

type ProbeOptions struct {
	Method      string // "auto", "logprobs", "sample"
	Quick       bool   // 4 logprob probes / 8 sampling probes
	Samples     int    // per sampling prompt (default 20; sequential checks at 10, 20, ...)
	Concurrency int
	MaxTokens   int
	Alpha       float64
	Thresholds  Thresholds
	// Reference, when non-nil during "sample" mode, enables sequential alpha-spending early stopping!
	Reference *EndpointSnapshot
}

type openAIChatResp struct {
	Model             string `json:"model"`
	SystemFingerprint string `json:"system_fingerprint"`
	Choices           []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		Logprobs *struct {
			Content []struct {
				Token       string  `json:"token"`
				Logprob     float64 `json:"logprob"`
				TopLogprobs []struct {
					Token   string  `json:"token"`
					Logprob float64 `json:"logprob"`
				} `json:"top_logprobs"`
			} `json:"content"`
		} `json:"logprobs"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     *int `json:"prompt_tokens"`
		CompletionTokens *int `json:"completion_tokens"`
	} `json:"usage"`
}

func parseLogprobBody(resp openAIChatResp, maxCompared int) *LogprobAnswer {
	if len(resp.Choices) == 0 || resp.Choices[0].Logprobs == nil {
		return nil
	}
	raw := resp.Choices[0].Logprobs.Content
	if len(raw) == 0 {
		return nil
	}
	if resp.Usage != nil && resp.Usage.CompletionTokens != nil {
		gen := *resp.Usage.CompletionTokens
		if len(raw) < min(gen, maxCompared)-MaxMissingLogprobs {
			return nil
		}
	}
	var toks []AnswerToken
	for _, item := range raw {
		if len(toks) == maxCompared {
			break
		}
		if math.IsNaN(item.Logprob) || math.IsInf(item.Logprob, 0) {
			return nil
		}
		if strings.TrimSpace(item.Token) == "" {
			continue
		}
		var top []TokenLogprob
		for _, alt := range item.TopLogprobs {
			if len(top) >= TopLogprobs {
				break
			}
			if !math.IsNaN(alt.Logprob) && !math.IsInf(alt.Logprob, 0) {
				top = append(top, TokenLogprob{Token: alt.Token, Logprob: alt.Logprob})
			}
		}
		toks = append(toks, AnswerToken{Token: item.Token, Logprob: item.Logprob, Top: top})
	}
	if len(toks) == 0 {
		return nil
	}
	return &LogprobAnswer{Tokens: toks}
}

func callChat(ctx context.Context, client *http.Client, t Target, msgs []Message, maxTokens int, temp *float64, topLP *int) (openAIChatResp, error) {
	var out openAIChatResp
	base := strings.TrimRight(t.BaseURL, "/")
	if !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	body := map[string]any{
		"model":      t.Model,
		"messages":   msgs,
		"max_tokens": maxTokens,
	}
	if temp != nil {
		body["temperature"] = *temp
	}
	if topLP != nil {
		body["logprobs"] = true
		body["top_logprobs"] = *topLP
	}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", "application/json")
	if t.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+t.APIKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return out, err
	}
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes[:min(len(respBytes), 240)])))
	}
	if err := json.Unmarshal(respBytes, &out); err != nil {
		return out, err
	}
	return out, nil
}

// TakeSnapshot fingerprints target using logprobs (auto-preferred) or sampling (with sequential early-stopping).
func TakeSnapshot(ctx context.Context, t Target, opts ProbeOptions) (*EndpointSnapshot, error) {
	client := &http.Client{Timeout: 90 * time.Second}
	method := opts.Method
	if method == "" {
		method = "auto"
	}
	conc := opts.Concurrency
	if conc <= 0 {
		conc = 4
	}
	th := opts.Thresholds
	if th.MaxScore <= 0 {
		th = DefaultThresholds()
	}
	alpha := opts.Alpha
	if alpha <= 0 {
		alpha = DefaultAlpha
	}
	lpProbes := BuiltinLogprobProbes
	smProbes := BuiltinSamplingProbes
	if opts.Quick {
		lpProbes = lpProbes[:4]
		smProbes = smProbes[:8]
	}

	modelsMap := map[string]bool{}
	fpsMap := map[string]bool{}
	var metaMu sync.Mutex
	note := func(r openAIChatResp) {
		metaMu.Lock()
		if r.Model != "" {
			modelsMap[r.Model] = true
		}
		if r.SystemFingerprint != "" {
			fpsMap[r.SystemFingerprint] = true
		}
		metaMu.Unlock()
	}

	zero := 0.0
	top5 := TopLogprobs
	lpMaxTok := opts.MaxTokens
	if lpMaxTok <= 0 {
		lpMaxTok = 64
	}

	wantLP := method == "logprobs"
	var firstResp *openAIChatResp
	if method == "auto" && len(lpProbes) > 0 {
		r, err := callChat(ctx, client, t, lpProbes[0], lpMaxTok, &zero, &top5)
		if err == nil && parseLogprobBody(r, ComparedTokens) != nil {
			wantLP = true
			firstResp = &r
			note(r)
		}
	}

	snap := &EndpointSnapshot{Target: t}
	if wantLP {
		snap.Method = "logprobs"
		snap.LogprobAsks = make([][]*LogprobAnswer, len(lpProbes))
		snap.PromptTokens = make([]*int, len(lpProbes))
		sem := make(chan struct{}, conc)
		var wg sync.WaitGroup
		var firstErr error
		var errMu sync.Mutex
		for i, probe := range lpProbes {
			wg.Add(1)
			go func(idx int, msgs []Message) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				var r1 openAIChatResp
				var err error
				if idx == 0 && firstResp != nil {
					r1 = *firstResp
				} else {
					r1, err = callChat(ctx, client, t, msgs, lpMaxTok, &zero, &top5)
					if err == nil {
						note(r1)
					}
				}
				if err != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					errMu.Unlock()
					return
				}
				a1 := parseLogprobBody(r1, ComparedTokens)
				var a2 *LogprobAnswer
				if r2, err2 := callChat(ctx, client, t, msgs, lpMaxTok, &zero, &top5); err2 == nil {
					note(r2)
					a2 = parseLogprobBody(r2, ComparedTokens)
				}
				metaMu.Lock()
				snap.LogprobAsks[idx] = []*LogprobAnswer{a1, a2}
				if r1.Usage != nil {
					snap.PromptTokens[idx] = r1.Usage.PromptTokens
				}
				metaMu.Unlock()
			}(i, probe)
		}
		wg.Wait()
		hasAny := false
		ask1 := make([][]*LogprobAnswer, len(lpProbes))
		ask2 := make([][]*LogprobAnswer, len(lpProbes))
		for i, asks := range snap.LogprobAsks {
			if len(asks) > 0 && asks[0] != nil {
				hasAny = true
				ask1[i] = []*LogprobAnswer{asks[0]}
			}
			if len(asks) > 1 && asks[1] != nil {
				ask2[i] = []*LogprobAnswer{asks[1]}
			}
		}
		if !hasAny {
			if firstErr != nil {
				return nil, fmt.Errorf("%s: logprobs unavailable (%w)", t.Label, firstErr)
			}
			return nil, fmt.Errorf("%s: endpoint returned no usable logprobs", t.Label)
		}
		selfCmp := CompareLogprobAsks(ask1, ask2, th, min(MinComparedPrompts, len(lpProbes)))
		snap.SelfConsistency = &selfCmp
	} else {
		snap.Method = "sample"
		totalSamples := opts.Samples
		if totalSamples <= 0 {
			totalSamples = 20
		}
		smMaxTok := opts.MaxTokens
		if smMaxTok <= 0 {
			smMaxTok = 256
		}
		snap.SampledAnswers = make([][]string, len(smProbes))
		snap.PromptTokens = make([]*int, len(smProbes))

		// Sequential alpha-spending stages (e.g. 10 -> 20 -> 40) when comparing against a reference!
		var stages []int
		if opts.Reference != nil && len(opts.Reference.SampledAnswers) > 0 && totalSamples > MinSamples {
			for s := MinSamples; s < totalSamples; s *= 2 {
				stages = append(stages, s)
			}
		}
		stages = append(stages, totalSamples)
		spent := 0
		for si, targetN := range stages {
			batchN := targetN - spent
			spent = targetN
			type job struct{ pIdx int }
			var jobs []job
			for pi := range smProbes {
				for k := 0; k < batchN; k++ {
					jobs = append(jobs, job{pIdx: pi})
				}
			}
			sem := make(chan struct{}, conc)
			var wg sync.WaitGroup
			var firstErr error
			var okCount int
			for _, jb := range jobs {
				wg.Add(1)
				go func(pIdx int) {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()
					r, err := callChat(ctx, client, t, smProbes[pIdx], smMaxTok, nil, nil)
					metaMu.Lock()
					defer metaMu.Unlock()
					if err != nil {
						if firstErr == nil {
							firstErr = err
						}
						return
					}
					okCount++
					noteUnlocked := func() {
						if r.Model != "" {
							modelsMap[r.Model] = true
						}
						if r.SystemFingerprint != "" {
							fpsMap[r.SystemFingerprint] = true
						}
					}
					noteUnlocked()
					if snap.PromptTokens[pIdx] == nil && r.Usage != nil {
						snap.PromptTokens[pIdx] = r.Usage.PromptTokens
					}
					if len(r.Choices) > 0 {
						if ans := NormalizeAnswer(r.Choices[0].Message.Content); ans != "" {
							snap.SampledAnswers[pIdx] = append(snap.SampledAnswers[pIdx], ans)
						}
					}
				}(jb.pIdx)
			}
			wg.Wait()
			if okCount == 0 && firstErr != nil {
				return nil, firstErr
			}
			// Alpha-spending early stop check (O'Brien-Fleming / Bonferroni spending across stages)
			if opts.Reference != nil && si+1 < len(stages) {
				stageAlpha := alpha / float64(len(stages)*2)
				cmp := CompareSamples(opts.Reference.SampledAnswers, snap.SampledAnswers, 2500, 1, stageAlpha)
				if cmp.Verdict == "different" {
					snap.EarlyStoppedAt = targetN
					break
				}
			}
		}
	}

	for m := range modelsMap {
		snap.ReportedModels = append(snap.ReportedModels, m)
	}
	sort.Strings(snap.ReportedModels)
	for fp := range fpsMap {
		snap.SystemFingerprints = append(snap.SystemFingerprints, fp)
	}
	sort.Strings(snap.SystemFingerprints)
	return snap, nil
}

type PairReport struct {
	A        Target              `json:"a"`
	B        Target              `json:"b"`
	Verdict  string              `json:"verdict"`
	Input    InputComparison     `json:"input"`
	Logprobs *LogprobComparison  `json:"logprobs,omitempty"`
	Sampling *SamplingComparison `json:"sampling,omitempty"`
	Notes    []string            `json:"notes,omitempty"`
}

func CompareEndpointSnapshots(a, b *EndpointSnapshot, th Thresholds, alpha float64) PairReport {
	if th.MaxScore <= 0 {
		th = DefaultThresholds()
	}
	if alpha <= 0 {
		alpha = DefaultAlpha
	}
	rep := PairReport{
		A:     a.Target,
		B:     b.Target,
		Input: CompareInput(a.PromptTokens, b.PromptTokens),
	}
	if len(a.LogprobAsks) > 0 && len(b.LogprobAsks) > 0 {
		minP := min(MinComparedPrompts, min(len(a.LogprobAsks), len(b.LogprobAsks)))
		lp := CompareLogprobAsks(a.LogprobAsks, b.LogprobAsks, th, minP)
		rep.Logprobs = &lp
		rep.Verdict = lp.Verdict
	} else if len(a.SampledAnswers) > 0 && len(b.SampledAnswers) > 0 {
		sm := CompareSamples(a.SampledAnswers, b.SampledAnswers, DefaultPermutations, 1, alpha)
		sm.EarlyStoppedAt = max(a.EarlyStoppedAt, b.EarlyStoppedAt)
		rep.Sampling = &sm
		rep.Verdict = sm.Verdict
	} else {
		rep.Verdict = "inconclusive"
		rep.Notes = append(rep.Notes, "one endpoint reported logprobs while the other used sampling")
	}
	if strings.Join(a.SystemFingerprints, ",") != strings.Join(b.SystemFingerprints, ",") {
		rep.Notes = append(rep.Notes, fmt.Sprintf("system_fingerprint differs: %v vs %v", a.SystemFingerprints, b.SystemFingerprints))
	}
	return rep
}

// ---- 1-Probe Golden Drift Canary ----

type CanarySignature struct {
	TakenAt time.Time      `json:"taken_at"`
	Logprob *LogprobAnswer `json:"logprob,omitempty"`
	Text    string         `json:"text,omitempty"`
}

var canaryProbe = []Message{
	{Role: "user", Content: "What is 17 times 23? Show the working in two short steps."},
}

// CaptureCanary runs a single 16-token greedy probe (~50-150ms) to record an instance's golden output.
func CaptureCanary(ctx context.Context, baseURL, model string) (*CanarySignature, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 10 * time.Second}
	zero := 0.0
	top5 := TopLogprobs
	t := Target{Label: model, BaseURL: baseURL, Model: model}
	r, err := callChat(ctx, client, t, canaryProbe, 16, &zero, &top5)
	if err == nil {
		if lp := parseLogprobBody(r, 16); lp != nil {
			return &CanarySignature{TakenAt: time.Now(), Logprob: lp}, nil
		}
		if len(r.Choices) > 0 && r.Choices[0].Message.Content != "" {
			return &CanarySignature{TakenAt: time.Now(), Text: strings.TrimSpace(r.Choices[0].Message.Content)}, nil
		}
	}
	// Fallback without logprobs param for strict non-logprob engines
	r2, err2 := callChat(ctx, client, t, canaryProbe, 16, &zero, nil)
	if err2 != nil {
		if err != nil {
			return nil, err
		}
		return nil, err2
	}
	var txt string
	if len(r2.Choices) > 0 {
		txt = strings.TrimSpace(r2.Choices[0].Message.Content)
	}
	return &CanarySignature{TakenAt: time.Now(), Text: txt}, nil
}

// CheckCanary compares a fresh 1-probe canary against the golden boot signature.
// Returns (drifted, detail). Only flags drift when logprob answers diverge beyond NearTieNats
// or when an empty/corrupt response is returned.
func CheckCanary(golden, current *CanarySignature) (bool, string) {
	if golden == nil || current == nil {
		return false, ""
	}
	if golden.Logprob != nil && current.Logprob != nil {
		cmp := CompareAnswers(golden.Logprob, current.Logprob, NearTieNats)
		if cmp.Diverged {
			delta := 0.0
			if cmp.MeanDelta != nil {
				delta = *cmp.MeanDelta
			}
			pos := -1
			if cmp.FirstDifference != nil {
				pos = *cmp.FirstDifference
			}
			return true, fmt.Sprintf("golden logprob canary diverged at token %d (mean |Δlogprob|=%.3f)", pos, delta)
		}
		if cmp.MeanDelta != nil && *cmp.MeanDelta > DefaultMaxScore {
			return true, fmt.Sprintf("golden logprob canary drifted (mean |Δlogprob|=%.3f > %.2f)", *cmp.MeanDelta, DefaultMaxScore)
		}
		return false, ""
	}
	if golden.Text != "" && current.Text == "" {
		return true, "golden canary returned empty completion"
	}
	return false, ""
}
