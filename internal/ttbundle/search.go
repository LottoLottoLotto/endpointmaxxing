package ttbundle

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// SearchHit is one bundle returned by `ttx search`.
type SearchHit struct {
	ID        string `json:"id"`
	Source    string `json:"source"` // "catalog" | "huggingface"
	Kind      string `json:"kind,omitempty"`
	Devices   int    `json:"devices,omitempty"`
	Arch      string `json:"arch,omitempty"`
	Summary   string `json:"summary,omitempty"`
	Downloads int    `json:"downloads,omitempty"`
}

// Search matches query against the curated builtin catalog and optionally the
// Hugging Face Hub for community Tenstorrent bare-metal and tt-model bundles.
func Search(ctx context.Context, query string, includeHub bool) ([]SearchHit, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	seen := map[string]bool{}
	var out []SearchHit

	for _, c := range Catalog() {
		hay := strings.ToLower(c.ID + " " + c.Title + " " + c.HFRepo + " " + c.WeightsRepo + " " + strings.Join(c.Tags, " "))
		if q == "" || strings.Contains(hay, q) {
			out = append(out, SearchHit{
				ID:      c.ID,
				Source:  "catalog",
				Kind:    c.Kind,
				Devices: c.Devices,
				Arch:    c.Arch,
				Summary: c.Headline,
			})
			seen[strings.ToLower(c.HFRepo)] = true
		}
	}

	if !includeHub {
		return out, nil
	}

	searchTerm := strings.TrimSpace(query)
	if searchTerm == "" {
		searchTerm = "tt-model"
	}
	u := fmt.Sprintf("%s/api/models?search=%s&limit=25&sort=downloads&direction=-1",
		strings.TrimRight(HFBaseURL, "/"), url.QueryEscape(searchTerm))
	client := &http.Client{Timeout: 15 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return out, err
	}
	if tok := hfToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := client.Do(req)
	if err != nil {
		return out, fmt.Errorf("huggingface search: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("huggingface search: HTTP %d", resp.StatusCode)
	}
	var models []struct {
		ID        string   `json:"id"`
		Downloads int      `json:"downloads"`
		Tags      []string `json:"tags"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&models); err != nil {
		return out, err
	}
	for _, m := range models {
		if seen[strings.ToLower(m.ID)] {
			continue
		}
		low := strings.ToLower(m.ID + " " + strings.Join(m.Tags, " "))
		if !strings.Contains(low, "tt-model") && !strings.Contains(low, "tenstorrent") && !strings.Contains(low, "qb2") && !strings.Contains(low, "p150") && !strings.Contains(low, "baremetal") && !strings.Contains(low, "wormhole") && !strings.Contains(low, "blackhole") {
			continue
		}
		kind := "ttnn-v6"
		if strings.Contains(low, "baremetal") || strings.Contains(low, "bare-metal") {
			kind = "baremetal"
		}
		out = append(out, SearchHit{
			ID:        m.ID,
			Source:    "huggingface",
			Kind:      kind,
			Summary:   "Hugging Face community bundle",
			Downloads: m.Downloads,
		})
	}
	return out, nil
}
