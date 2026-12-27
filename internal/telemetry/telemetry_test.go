package telemetry

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestClientSessionHeaderShape(t *testing.T) {
	s := NewClientSession()
	value := s.HeaderValue()
	if value == "" {
		t.Fatal("empty client session header")
	}
	var decoded struct {
		ID      string `json:"client_session_id"`
		StartTS int64  `json:"client_session_start_ts"`
	}
	if err := json.Unmarshal([]byte(value), &decoded); err != nil {
		t.Fatalf("header is not valid json: %v", err)
	}
	if decoded.ID != s.ID || decoded.StartTS != s.StartTS {
		t.Fatalf("header mismatch: %+v vs %+v", decoded, s)
	}
	if !strings.HasPrefix(value, `{"client_session_id":"`) {
		t.Fatalf("unexpected key order: %s", value)
	}
}

func TestIntakeEventFields(t *testing.T) {
	e := NewIntakeEvent("permission_query", "start", "Precise location diagnostics", "user-abc")
	line := e.NDJSON()
	if !strings.HasSuffix(line, "\n") {
		t.Fatal("intake line must end with newline")
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &raw); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if raw["version"] != "26.1226.91201" {
		t.Fatalf("version = %#v", raw["version"])
	}
	if raw["web_frontend"] != "codex_webview" || raw["codex_build_flavor"] != "prod" {
		t.Fatalf("codex fields wrong: %#v", raw)
	}
	usr, _ := raw["usr"].(map[string]any)
	if usr["user_id"] != "user-abc" || usr["auth_method"] != "chatgpt" {
		t.Fatalf("usr = %#v", usr)
	}
}

func TestIntakeAndRUMURLs(t *testing.T) {
	intake := IntakeURL("https://chatgpt.com", "req-1")
	if !strings.HasPrefix(intake, "https://chatgpt.com/ces/v1/telemetry/intake?ddforward=") {
		t.Fatalf("intake url = %s", intake)
	}
	if !strings.Contains(intake, "dd-api-key") {
		t.Fatalf("intake url missing api key: %s", intake)
	}
	rum := RUMURL("https://chatgpt.com", "req-2")
	if !strings.HasPrefix(rum, "https://chatgpt.com/awe/api/v2/rum?") {
		t.Fatalf("rum url = %s", rum)
	}
	if !strings.Contains(rum, "ddsource=browser") || !strings.Contains(rum, "dd-request-id=req-2") {
		t.Fatalf("rum url params wrong: %s", rum)
	}
}

func TestStatscCounterTags(t *testing.T) {
	body, err := EncodeStatsc([]Counter{{
		Namespace: "default",
		Metric:    "conversation.milestone.finished",
		Tags:      StatscTags(map[string]string{"model_slug": "auto"}),
		Value:     1,
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Counters []map[string]any `json:"counters"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("invalid statsc body: %v", err)
	}
	if len(raw.Counters) != 1 {
		t.Fatalf("counters = %#v", raw.Counters)
	}
	tags, _ := raw.Counters[0]["tags"].(map[string]any)
	if tags["web_frontend"] != "codex_webview" || tags["model_slug"] != "auto" || tags["user_agent_app_version"] != "26.1226.91201" {
		t.Fatalf("tags = %#v", tags)
	}
}

func TestEncodeStatsc(t *testing.T) {
	empty, err := EncodeStatsc(nil, nil)
	if err != nil || string(empty) != `{"counters":[],"histograms":[],"client_type":"web"}` {
		t.Fatalf("empty batch = %s, err = %v", empty, err)
	}
	h := Histogram{Namespace: "default", Metric: "latency", Tags: StatscTags(nil), Values: []float64{0, 1.25}}
	b, err := EncodeStatsc([]Counter{{Metric: "requests", Value: 1}}, []Histogram{h})
	if err != nil {
		t.Fatal(err)
	}
	var batch struct {
		Counters   []Counter `json:"counters"`
		Histograms []struct {
			Values []float64 `json:"values"`
		} `json:"histograms"`
		ClientType string `json:"client_type"`
	}
	if err := json.Unmarshal(b, &batch); err != nil {
		t.Fatal(err)
	}
	if batch.ClientType != "web" || len(batch.Counters) != 1 || len(batch.Histograms) != 1 {
		t.Fatalf("batch = %s", b)
	}
	if v := batch.Histograms[0].Values; len(v) != 2 || v[0] != 0 || v[1] != 1.25 {
		t.Fatalf("values = %v", v)
	}
	h.Values = []float64{math.NaN()}
	if _, err := EncodeStatsc(nil, []Histogram{h}); err == nil {
		t.Fatal("expected error for NaN sample")
	}
}
