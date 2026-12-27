// Package detect finds OpenAI-compatible model servers already running on this machine (vLLM, SGLang,
// llama.cpp, Ollama, LM Studio, TGI and others) so they can be added to emx as endpoints.
//
// Only loopback addresses are probed, by literal IP, with a client that has no proxy, follows no redirects,
// sends no credentials and has strict timeouts. Candidates are well-known engine ports plus (Linux) the TCP
// ports listening on loopback or a wildcard address from /proc/net/tcp{,6}; at most CandidatePortsMax are
// tried and the scan stops after ScanBudget.
//
// Adapted from WS Model Proxy's runtime detection (https://github.com/FlyCockpit/ws-model-proxy,
// apps/cli/src/services/runtimes/detect.rs and host/engine.rs; MIT, Copyright (c) 2026 FlyCockpit LLC, by
// Christopher Kapic). See NOTICE.
package detect

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Engines a server can be identified as.
const (
	EngineVLLM     = "vllm"
	EngineSGLang   = "sglang"
	EngineLlamaCpp = "llama.cpp"
	EngineOllama   = "ollama"
	EngineLMStudio = "lmstudio"
	EngineTGI      = "tgi"
	EngineOpenAI   = "openai" // answers the OpenAI API; which engine is not known
)

const (
	// CandidatePortsMax is the most ports one scan probes.
	CandidatePortsMax = 64
	// ScanBudget: no port starts probing after this much of a scan has passed.
	ScanBudget     = 10 * time.Second
	connectTimeout = 300 * time.Millisecond
	requestTimeout = 1500 * time.Millisecond
	scanWorkers    = 8
	bodyLimit      = 4 << 20
	modelsMax      = 256
	modelIDMax     = 256
	versionMax     = 80
)

// WellKnownPorts are engine defaults and common alternates, most likely first.
var WellKnownPorts = []int{
	8000,  // vLLM
	30000, // SGLang
	8080,  // llama.cpp server, TGI (container), LocalAI
	11434, // Ollama
	1234,  // LM Studio
	3000,  // TGI (launcher default)
	8001, 8002, 8003, 8081, 8082, 5000, 5001, 8008, 8010, 8888, 9000, 30001,
}

// neverProbed are ports that are never an HTTP model server (databases, brokers, dev servers that answer
// anything): not probed even when listening.
var neverProbed = []int{1433, 1521, 2019, 2375, 2376, 2379, 2380, 3306, 4369, 4646, 5432, 5672, 5900, 6379, 6443,
	8300, 8301, 8302, 8500, 9042, 9092, 9200, 9222, 9300, 10250, 10255, 11211, 15672, 25672, 27017, 27018,
	27019, 50051}

// Server is one server found.
type Server struct {
	// URL is the server's root (http://127.0.0.1:11434); its API is under /v1.
	URL     string   `json:"url"`
	Port    int      `json:"port"`
	Engine  string   `json:"engine"`
	Version string   `json:"version,omitempty"`
	Models  []string `json:"models"`
}

// Fetch gets route (relative to the server root, no leading slash); ok is false on any failure or non-200.
type Fetch func(route string) (body string, ok bool)

// Probe identifies one server through fetch. nil when it does not serve the OpenAI API. Pure over fetch.
func Probe(fetch Fetch) *Server {
	type answer struct {
		body string
		ok   bool
	}
	cache := map[string]answer{}
	get := func(route string) (string, bool) {
		a, hit := cache[route]
		if !hit {
			a.body, a.ok = fetch(route)
			cache[route] = a
		}
		return a.body, a.ok
	}
	tgi := func() (string, string, bool) {
		body, ok := get("info")
		if !ok {
			return "", "", false
		}
		return ParseTGIInfo(body)
	}
	body, answered := get("v1/models")
	models, owners, listed := ParseModelList(body)
	if !answered || !listed {
		// TGI builds without /v1/models still serve /v1/chat/completions.
		id, v, ok := tgi()
		if !ok {
			return nil
		}
		s := &Server{Engine: EngineTGI, Version: v, Models: []string{}}
		if reportable(id, modelIDMax) {
			s.Models = []string{id}
		}
		return s
	}
	engine := engineFromOwners(owners)
	if engine == "" {
		engine = fingerprint(get)
	}
	s := &Server{Engine: engine, Models: models}
	switch engine {
	case EngineVLLM:
		s.Version = versionField(get, "version", "version")
	case EngineSGLang:
		s.Version = versionField(get, "get_server_info", "version")
	case EngineLlamaCpp:
		s.Version = versionField(get, "props", "build_info")
	case EngineOllama:
		s.Version = versionField(get, "api/version", "version")
	case EngineOpenAI:
		if _, v, ok := tgi(); ok {
			s.Engine, s.Version = EngineTGI, v
		}
	}
	return s
}

// fingerprint names the engine behind a model list that does not: llama.cpp's /props, SGLang's
// /get_server_info, Ollama's /api/version, LM Studio's /api/v0/models.
func fingerprint(get Fetch) string {
	if body, ok := get("props"); ok && jsonHas(body, "default_generation_settings", "total_slots") {
		return EngineLlamaCpp
	}
	if body, ok := get("get_server_info"); ok && jsonHas(body, "version") {
		return EngineSGLang
	}
	if body, ok := get("api/version"); ok && jsonHas(body, "version") {
		return EngineOllama
	}
	if body, ok := get("api/v0/models"); ok {
		if _, _, listed := ParseModelList(body); listed {
			return EngineLMStudio
		}
	}
	return EngineOpenAI
}

func jsonHas(body string, keys ...string) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &m) != nil {
		return false
	}
	for _, k := range keys {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

func versionField(get Fetch, route, key string) string {
	body, ok := get(route)
	if !ok {
		return ""
	}
	var m map[string]any
	if json.Unmarshal([]byte(body), &m) != nil {
		return ""
	}
	v, _ := m[key].(string)
	v = strings.TrimSpace(v)
	if !reportable(v, versionMax) {
		return ""
	}
	return v
}

// engineFromOwners is the engine owned_by names, when every model agrees on one emx knows.
func engineFromOwners(owners []string) string {
	kind := func(o string) string {
		switch o {
		case "vllm":
			return EngineVLLM
		case "sglang":
			return EngineSGLang
		case "llamacpp":
			return EngineLlamaCpp
		}
		return ""
	}
	if len(owners) == 0 {
		return ""
	}
	first := kind(owners[0])
	for _, o := range owners {
		if kind(o) != first {
			return ""
		}
	}
	return first
}

// ParseModelList reads a GET /v1/models answer: model ids and owned_by values. ok is false when the body
// is not a model list (only rows marked "object": "model" are models; Ollama answers "data": null with no
// models pulled).
func ParseModelList(body string) (ids, owners []string, ok bool) {
	var list struct {
		Object string            `json:"object"`
		Data   []json.RawMessage `json:"data"`
	}
	if json.Unmarshal([]byte(body), &list) != nil {
		return nil, nil, false
	}
	type row struct {
		Object  any `json:"object"`
		ID      any `json:"id"`
		OwnedBy any `json:"owned_by"`
	}
	var rows []row
	anyModel := false
	for _, raw := range list.Data {
		var r row
		if json.Unmarshal(raw, &r) != nil {
			continue
		}
		if r.Object == "model" {
			anyModel = true
		}
		rows = append(rows, r)
	}
	switch {
	case anyModel:
	case list.Object == "list" && len(list.Data) == 0:
		return []string{}, nil, true
	default:
		return nil, nil, false
	}
	seen := map[string]bool{}
	ids = []string{}
	for _, r := range rows {
		id, isStr := r.ID.(string)
		if r.Object != "model" || !isStr {
			continue
		}
		if o, ok := r.OwnedBy.(string); ok {
			owners = append(owners, o)
		}
		if reportable(id, modelIDMax) && len(ids) < modelsMax && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, owners, true
}

// ParseTGIInfo reads TGI's GET /info, recognized by its router name: the model id and version.
func ParseTGIInfo(body string) (model, version string, ok bool) {
	var info struct {
		ModelID string `json:"model_id"`
		Version string `json:"version"`
		Router  string `json:"router"`
	}
	if json.Unmarshal([]byte(body), &info) != nil {
		return "", "", false
	}
	if !strings.HasPrefix(info.Router, "text-generation-router") && !strings.HasPrefix(info.Router, "text-embeddings-router") {
		return "", "", false
	}
	v := strings.TrimSpace(info.Version)
	if !reportable(v, versionMax) {
		v = ""
	}
	return info.ModelID, v, true
}

// reportable is text fit to show and store: non-empty, untrimmed, bounded, without control characters.
func reportable(s string, max int) bool {
	if s == "" || len(s) > max || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

// Listening is the address family a port listens on at loopback or a wildcard address.
type Listening struct{ V4, V6 bool }

// ListeningPorts reads the TCP ports this machine listens on at loopback or a wildcard address (Linux);
// empty elsewhere.
func ListeningPorts() map[int]Listening {
	ports := map[int]Listening{}
	for _, t := range []struct {
		path string
		v6   bool
	}{{"/proc/net/tcp", false}, {"/proc/net/tcp6", true}} {
		if data, err := os.ReadFile(t.path); err == nil {
			MergeListening(ports, string(data), t.v6)
		}
	}
	return ports
}

// MergeListening folds one /proc/net/tcp (or tcp6) table into ports.
func MergeListening(ports map[int]Listening, table string, v6 bool) {
	lines := strings.Split(table, "\n")
	for _, l := range lines[min(1, len(lines)):] {
		f := strings.Fields(l)
		if len(f) < 4 || f[3] != "0A" { // 0A is TCP_LISTEN
			continue
		}
		addr, portHex, ok := strings.Cut(f[1], ":")
		if !ok {
			continue
		}
		port, err := strconv.ParseUint(portHex, 16, 16)
		if err != nil {
			continue
		}
		var family int // 4, 6 or 0 (not loopback or wildcard)
		if v6 {
			family = v6LoopbackOrAny(addr)
		} else if v4LoopbackOrAny(addr) {
			family = 4
		}
		if family == 0 {
			continue
		}
		e := ports[int(port)]
		if family == 6 {
			e.V6 = true
		} else {
			e.V4 = true
		}
		ports[int(port)] = e
	}
}

// v4LoopbackOrAny: the kernel prints the address as one host-order (little-endian here) u32 in hex.
func v4LoopbackOrAny(h string) bool {
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != 4 {
		return false
	}
	ip := net.IPv4(b[3], b[2], b[1], b[0])
	return ip.IsUnspecified() || ip.IsLoopback()
}

// v6LoopbackOrAny: four host-order u32 words. :: and ::1 are IPv6 listeners (6); a v4-mapped loopback or
// wildcard is an IPv4 one (4); anything else 0.
func v6LoopbackOrAny(h string) int {
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != 16 {
		return 0
	}
	ip := make(net.IP, 16)
	for w := range 4 {
		for i := range 4 {
			ip[w*4+i] = b[w*4+3-i]
		}
	}
	if v4 := ip.To4(); v4 != nil && !ip.Equal(net.IPv6zero) {
		if v4.IsLoopback() || v4.IsUnspecified() {
			return 4
		}
		return 0
	}
	if ip.IsLoopback() || ip.IsUnspecified() {
		return 6
	}
	return 0
}

// CandidatePorts are the well-known ports first, then other listening ports (1024 and up) in order, without
// the skipped and never-probed ones, at most CandidatePortsMax.
func CandidatePorts(wellKnown []int, listening map[int]Listening, skip map[int]bool) []int {
	var others []int
	for p := range listening {
		if p >= 1024 {
			others = append(others, p)
		}
	}
	sort.Ints(others)
	var out []int
	seen := map[int]bool{}
	for _, p := range append(slices.Clone(wellKnown), others...) {
		if p <= 0 || skip[p] || seen[p] || slices.Contains(neverProbed, p) {
			continue
		}
		seen[p] = true
		out = append(out, p)
		if len(out) == CandidatePortsMax {
			break
		}
	}
	return out
}

// client is for loopback probes only: no proxy (the environment's would carry a loopback request
// elsewhere), no redirects, strict timeouts, no credentials.
var client = &http.Client{
	Timeout: requestTimeout,
	Transport: &http.Transport{
		Proxy:             nil,
		DialContext:       (&net.Dialer{Timeout: connectTimeout}).DialContext,
		DisableKeepAlives: true,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// get fetches url, at most bodyLimit bytes; ok only for a 200.
func get(ctx context.Context, c *http.Client, url, key string) (string, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", false
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, bodyLimit+1))
	if err != nil || len(b) > bodyLimit {
		return "", false
	}
	return string(b), true
}

// reachable is the loopback root a port answers on: the family /proc reports first, else IPv4 then IPv6.
func reachable(port int, l Listening, known bool) string {
	v4 := "127.0.0.1:" + strconv.Itoa(port)
	v6 := "[::1]:" + strconv.Itoa(port)
	order := []string{v4, v6}
	if known && l.V6 && !l.V4 {
		order = []string{v6, v4}
	}
	for _, a := range order {
		if c, err := net.DialTimeout("tcp", a, connectTimeout); err == nil {
			c.Close()
			return "http://" + a
		}
	}
	return ""
}

// Scan probes this machine's candidate ports, skipping skip (ports of instances emx runs). Servers are
// returned in candidate order (well-known first).
func Scan(ctx context.Context, skip map[int]bool) []Server {
	listening := ListeningPorts()
	candidates := CandidatePorts(WellKnownPorts, listening, skip)
	ctx, cancel := context.WithTimeout(ctx, ScanBudget)
	defer cancel()
	found := make([]*Server, len(candidates))
	next := make(chan int)
	var wg sync.WaitGroup
	for range scanWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				found[i] = probePort(ctx, candidates[i], listening)
			}
		}()
	}
feed:
	for i := range candidates {
		select {
		case next <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(next)
	wg.Wait()
	var out []Server
	for _, s := range found {
		if s != nil {
			out = append(out, *s)
		}
	}
	return out
}

func probePort(ctx context.Context, port int, listening map[int]Listening) *Server {
	l, known := listening[port]
	root := reachable(port, l, known)
	if root == "" {
		return nil
	}
	s := Probe(func(route string) (string, bool) {
		if ctx.Err() != nil {
			return "", false
		}
		return get(ctx, client, root+"/"+route, "")
	})
	if s == nil {
		return nil
	}
	s.URL, s.Port = root, port
	return s
}

// ErrNotModelList is a /v1/models answer that is not a model list.
var ErrNotModelList = errors.New("the answer to /v1/models is not a model list")

// Models lists the models of the server at root (its /v1/models), with key when it needs one.
func Models(ctx context.Context, c *http.Client, root, key string) ([]string, error) {
	body, ok := get(ctx, c, strings.TrimRight(root, "/")+"/v1/models", key)
	if !ok {
		return nil, errors.New("no answer from " + root + "/v1/models")
	}
	ids, _, ok := ParseModelList(body)
	if !ok {
		return nil, ErrNotModelList
	}
	return ids, nil
}
