package cmd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ondrejsikax/metrics-generator/internal/config"
)

func server(t *testing.T) *httptest.Server {
	t.Helper()
	cfg := config.Defaults()
	cfg.Tick = 50 * time.Millisecond
	cfg.Service = "api"
	srv, loop, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv.HangLimit = 300 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go loop(ctx)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	time.Sleep(200 * time.Millisecond)
	return ts
}

func do(t *testing.T, method, url, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func TestEndToEnd(t *testing.T) {
	ts := server(t)

	code, body := do(t, "GET", ts.URL+"/metrics", "")
	if code != 200 || !strings.Contains(body, `http_requests_total{method=`) || !strings.Contains(body, `service="api"`) {
		t.Fatalf("metrics: %d\n%s", code, body)
	}
	for _, name := range []string{"http_request_duration_seconds_bucket", "http_request_duration_summary_seconds", "http_requests_in_flight", "queue_depth", "process_memory_bytes", "disk_free_bytes", "app_build_info"} {
		if !strings.Contains(body, name) {
			t.Errorf("metrics: %s missing", name)
		}
	}

	if code, body = do(t, "PATCH", ts.URL+"/api/knobs", `{"values":{"target_down":"500"}}`); code != 200 {
		t.Fatalf("patch: %d %s", code, body)
	}
	if code, _ = do(t, "GET", ts.URL+"/metrics", ""); code != 500 {
		t.Fatalf("target down 500: got %d", code)
	}
	do(t, "PATCH", ts.URL+"/api/knobs", `{"values":{"target_down":"hang"}}`)
	start := time.Now()
	code, _ = do(t, "GET", ts.URL+"/metrics", "")
	if code != 503 || time.Since(start) < 250*time.Millisecond {
		t.Fatalf("hang: got %d after %s", code, time.Since(start))
	}
	do(t, "PATCH", ts.URL+"/api/knobs", `{"values":{"target_down":0}}`)

	if code, body = do(t, "PATCH", ts.URL+"/api/knobs", `{"values":{"error_rate":101}}`); code != 400 || !strings.Contains(body, "error_rate") {
		t.Fatalf("validation: %d %s", code, body)
	}
	if code, _ = do(t, "PATCH", ts.URL+"/api/knobs", `{"bogus":1}`); code != 400 {
		t.Fatalf("unknown field: %d", code)
	}

	code, body = do(t, "POST", ts.URL+"/api/presets/error-burst/start", `{"duration":"1m","params":{"percent":30}}`)
	if code != 200 || !strings.Contains(body, `"controls":["error_rate"]`) {
		t.Fatalf("preset start: %d %s", code, body)
	}
	var k struct {
		Values map[string]float64 `json:"values"`
		Owners map[string]string  `json:"owners"`
	}
	_, body = do(t, "GET", ts.URL+"/api/knobs", "")
	_ = json.Unmarshal([]byte(body), &k)
	if k.Values["error_rate"] != 30 || k.Owners["error_rate"] != "error-burst" {
		t.Fatalf("preset not applied: %s", body)
	}
	do(t, "POST", ts.URL+"/api/knobs/reset", "")
	_, body = do(t, "GET", ts.URL+"/api/presets", "")
	if strings.Contains(body, `"running":true`) {
		t.Fatal("reset must stop presets")
	}

	if code, _ = do(t, "POST", ts.URL+"/api/restart", ""); code != 200 {
		t.Fatalf("restart: %d", code)
	}
	var st struct{ Points []map[string]any }
	_, body = do(t, "GET", ts.URL+"/api/state?since=0", "")
	if err := json.Unmarshal([]byte(body), &st); err != nil || len(st.Points) == 0 {
		t.Fatalf("state: %v %s", err, body)
	}

	code, body = do(t, "GET", ts.URL+"/", "")
	if code != 200 || !strings.Contains(body, `data-knob="request_rate"`) || !strings.Contains(body, `data-preset="traffic-spike"`) {
		t.Fatalf("ui: %d", code)
	}
	for _, p := range []string{"/static/app.js", "/static/style.css", "/static/vendor/uPlot.iife.min.js", "/healthz", "/version"} {
		if code, _ = do(t, "GET", ts.URL+p, ""); code != 200 {
			t.Errorf("%s: %d", p, code)
		}
	}
}
