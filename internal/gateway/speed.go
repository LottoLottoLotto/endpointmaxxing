package gateway

import (
	"sync"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/store"
)

// ewmaAlpha weights recent request throughput observations (0.25 -> ~4-request half-life)
// so live hardware speed shifts (speculative decode regime, thermal throttling, batch load)
// take effect immediately without waiting for the 60s SQLite 30-day history poll.
const ewmaAlpha = 0.25

type ewmaModelSpeed struct {
	decodeTPS  float64
	prefillTPS float64
	samples    int
}

type speedTracker struct {
	mu     sync.RWMutex
	models map[string]ewmaModelSpeed
}

func (s *speedTracker) observe(rec *store.Request) {
	if rec == nil || rec.Model == "" || rec.Status >= 400 || rec.DurationMS == nil || *rec.DurationMS <= 0 {
		return
	}
	var decTPS, pfTPS float64
	queueMS := int64(0)
	if rec.QueueMS != nil && *rec.QueueMS > 0 {
		queueMS = *rec.QueueMS
	}
	if rec.TTFTMS != nil && *rec.TTFTMS > queueMS {
		pfMS := float64(*rec.TTFTMS - queueMS)
		if rec.PromptTokens != nil && *rec.PromptTokens > 8 && pfMS >= 2 {
			pfTPS = float64(*rec.PromptTokens) / (pfMS / 1000.0)
		}
		decMS := float64(*rec.DurationMS - *rec.TTFTMS)
		if rec.CompletionTokens != nil && *rec.CompletionTokens > 1 && decMS >= 2 {
			decTPS = float64(*rec.CompletionTokens-1) / (decMS / 1000.0)
		}
	} else if rec.CompletionTokens != nil && *rec.CompletionTokens >= 4 {
		runMS := float64(*rec.DurationMS - queueMS)
		if runMS >= 5 {
			decTPS = float64(*rec.CompletionTokens) / (runMS / 1000.0)
		}
	}
	if decTPS <= 0 && pfTPS <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.models == nil {
		s.models = map[string]ewmaModelSpeed{}
	}
	cur := s.models[rec.Model]
	if decTPS > 0 && decTPS < 100000 {
		if cur.decodeTPS <= 0 {
			cur.decodeTPS = decTPS
		} else {
			cur.decodeTPS = (1-ewmaAlpha)*cur.decodeTPS + ewmaAlpha*decTPS
		}
	}
	if pfTPS > 0 && pfTPS < 500000 {
		if cur.prefillTPS <= 0 {
			cur.prefillTPS = pfTPS
		} else {
			cur.prefillTPS = (1-ewmaAlpha)*cur.prefillTPS + ewmaAlpha*pfTPS
		}
	}
	cur.samples++
	s.models[rec.Model] = cur
}

func (s *speedTracker) get(model string) (decodeTPS, prefillTPS float64) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if m, ok := s.models[model]; ok {
		return m.decodeTPS, m.prefillTPS
	}
	return 0, 0
}
