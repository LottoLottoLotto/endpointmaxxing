package verify

import (
	"testing"
)

func TestCompareLogprobsNearTieAndCacheParity(t *testing.T) {
	a := &LogprobAnswer{Tokens: []AnswerToken{
		{Token: "<think>", Logprob: -0.01},
		{Token: "The", Logprob: -0.05, Top: []TokenLogprob{{Token: "The", Logprob: -0.05}, {Token: "A", Logprob: -3.10}}},
		{Token: "answer", Logprob: -0.70, Top: []TokenLogprob{{Token: "answer", Logprob: -0.70}, {Token: "result", Logprob: -0.75}}},
	}}
	bTie := &LogprobAnswer{Tokens: []AnswerToken{
		{Token: "The", Logprob: -0.06, Top: []TokenLogprob{{Token: "The", Logprob: -0.06}, {Token: "A", Logprob: -3.08}}},
		{Token: "result", Logprob: -0.71, Top: []TokenLogprob{{Token: "result", Logprob: -0.71}, {Token: "answer", Logprob: -0.74}}},
	}}
	cmpTie := CompareAnswers(a, bTie, NearTieNats)
	if cmpTie.Diverged || !cmpTie.NearTie {
		t.Fatalf("expected symmetric near-tie (not diverged), got %+v", cmpTie)
	}

	bDiv := &LogprobAnswer{Tokens: []AnswerToken{
		{Token: "The", Logprob: -0.06, Top: []TokenLogprob{{Token: "The", Logprob: -0.06}, {Token: "A", Logprob: -3.08}}},
		{Token: "banana", Logprob: -0.10, Top: []TokenLogprob{{Token: "banana", Logprob: -0.10}, {Token: "answer", Logprob: -2.80}}},
	}}
	cmpDiv := CompareAnswers(a, bDiv, NearTieNats)
	if !cmpDiv.Diverged || cmpDiv.NearTie {
		t.Fatalf("expected true divergence, got %+v", cmpDiv)
	}

	// Two-ask cache alignment: second ask matches a exactly -> score 0, agree true
	asksA := [][]*LogprobAnswer{{a, a}, {a, a}, {a, a}}
	asksB := [][]*LogprobAnswer{{bDiv, a}, {bTie, a}, {a, a}}
	res := CompareLogprobAsks(asksA, asksB, DefaultThresholds(), 3)
	if res.Verdict != "same" || res.Agree == nil || !*res.Agree {
		t.Fatalf("expected cache-aligned asks to agree, got %+v", res)
	}
}

func TestCompareInputConfounding(t *testing.T) {
	i10, i15, i20, i25, i31 := 10, 15, 20, 25, 31
	if c := CompareInput([]*int{&i10, &i20}, []*int{&i10, &i20}); c.Kind != "same" {
		t.Fatalf("want same, got %+v", c)
	}
	if c := CompareInput([]*int{&i10, &i20}, []*int{&i15, &i25}); c.Kind != "prefix" || c.Offset == nil || *c.Offset != 5 {
		t.Fatalf("want prefix +5, got %+v", c)
	}
	if c := CompareInput([]*int{&i10, &i20}, []*int{&i15, &i31}); c.Kind != "varies" {
		t.Fatalf("want varies, got %+v", c)
	}
}

func TestCompareSamplesPermutationAndCanary(t *testing.T) {
	sameA := [][]string{
		{"ember", "ember", "cinder", "ash", "ember", "cinder", "ember", "ash", "ember", "cinder"},
		{"tokyo", "kyoto", "tokyo", "osaka", "tokyo", "kyoto", "tokyo", "osaka", "tokyo", "kyoto"},
	}
	sameB := [][]string{
		{"ember", "cinder", "ember", "ash", "cinder", "ember", "ash", "ember", "cinder", "ember"},
		{"kyoto", "tokyo", "tokyo", "osaka", "tokyo", "kyoto", "osaka", "tokyo", "kyoto", "tokyo"},
	}
	cSame := CompareSamples(sameA, sameB, 2000, 1, 0.001)
	if cSame.Verdict != "same" || cSame.Informative != 2 {
		t.Fatalf("expected same distribution, got %+v", cSame)
	}

	diffB := [][]string{
		{"zephyr", "zephyr", "zephyr", "gale", "zephyr", "gale", "zephyr", "zephyr", "gale", "zephyr"},
		{"berlin", "paris", "berlin", "berlin", "paris", "berlin", "paris", "berlin", "berlin", "paris"},
	}
	cDiff := CompareSamples(sameA, diffB, 2000, 1, 0.01)
	if cDiff.Verdict != "different" {
		t.Fatalf("expected different distribution, got %+v", cDiff)
	}

	g := &CanarySignature{Logprob: &LogprobAnswer{Tokens: []AnswerToken{{Token: "391", Logprob: -0.01}}}}
	bad := &CanarySignature{Logprob: &LogprobAnswer{Tokens: []AnswerToken{{Token: "999", Logprob: -0.02}}}}
	if drifted, _ := CheckCanary(g, g); drifted {
		t.Fatal("identical canary flagged drift")
	}
	if drifted, why := CheckCanary(g, bad); !drifted || why == "" {
		t.Fatalf("corrupted canary not caught: drifted=%v why=%q", drifted, why)
	}
}
