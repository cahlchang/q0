package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestLocalModelAndCache(t *testing.T) {
	t.Setenv("LOGSQL_LOCAL_TOKEN", "")
	s := fresh(t, t.TempDir())
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "" || r.Header.Get("x-api-key") != "" {
			t.Error("unexpected credential on anonymous local request")
		}
		b, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/v1/chat/completions" || r.Method != "POST" || strings.Contains(string(b), "Private") || !strings.Contains(string(b), "ERROR") {
			t.Error("bad summary contract")
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"確認用の概要"}}]}`)
	}))
	defer srv.Close()
	s.model = provider{name: "local", endpoint: srv.URL + "/v1", model: "small"}
	if e := s.model.validate(); e != nil {
		t.Fatal(e)
	}
	write(t, s, "Private.log", `{"level":"ERROR","PrivateKey":"PrivateValue"}
`, false)
	q := request{Paths: []string{"Private.log"}}
	read(t, s, q)
	if requests.Load() != 0 {
		t.Fatal("unexpected model request")
	}
	for i := 0; i < 2; i++ {
		out, e := s.run(t.Context(), q, true, true)
		if e != nil || out.Summary == nil || out.Summary.Text != "確認用の概要" || out.Summary.Cached != (i == 1) {
			t.Fatal(out, e)
		}
	}
	if requests.Load() != 1 {
		t.Fatal("did not reuse summary")
	}
	write(t, s, "Private.log", `{"level":"WARN"}
`, true)
	if _, e := s.run(t.Context(), q, true, true); e != nil || requests.Load() != 2 {
		t.Fatal("did not renew stale summary", e)
	}
}

func TestSummariesExplicitlyOff(t *testing.T) {
	dir := t.TempDir()
	write(t, fresh(t, dir), "input.log", "ERROR example\n", false)
	err := run([]string{"inspect", "-root", dir, "-provider", "off", "-summary", "input.log"})
	if err == nil || !strings.Contains(err.Error(), "model summaries disabled") {
		t.Fatalf("expected a disabled provider, got %v", err)
	}
}

func TestModelBoundaries(t *testing.T) {
	for _, p := range []provider{
		{name: "local", endpoint: "http://example.org:1234/v1", model: "small"},
		{name: "local", endpoint: "http://127.0.0.1:1234/v1"},
		{name: "haiku", model: "unselected"},
		{name: "unknown"},
	} {
		if p.validate() == nil {
			t.Fatal("invalid model accepted", p)
		}
	}
	p := provider{name: "haiku", model: "claude-haiku-5-5"}
	if e := p.validate(); e != nil {
		t.Fatal(e)
	}
	out, e := decodeChat(p, strings.NewReader(`{"content":[{"type":"text","text":"short"}]}`))
	if e != nil || out.Text != "short" {
		t.Fatal(out, e)
	}
	if _, e = decodeChat(p, strings.NewReader(`{"choices":[]}`)); e == nil {
		t.Fatal("accepted bad reply")
	}
	t.Setenv("ANTHROPIC_API_KEY", "")
	if _, e = p.chat(t.Context(), ""); e == nil {
		t.Fatal("missing API key")
	}
}

func TestMCP(t *testing.T) {
	s := fresh(t, t.TempDir())
	s.model = provider{name: "off"}
	write(t, s, "input.log", "ERROR サンプル\n", false)
	srv := s.server(5*time.Second, false)
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1.0.0"}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	a, b := mcp.NewInMemoryTransports()
	ss, e := srv.Connect(ctx, a, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer ss.Close()
	cs, e := c.Connect(ctx, b, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer cs.Close()
	tools, e := cs.ListTools(ctx, nil)
	if e != nil || len(tools.Tools) != 2 {
		t.Fatal(tools, e)
	}
	for _, tool := range []string{"log_inspect", "log_query"} {
		params := map[string]any{"paths": []string{"input.log"}, "full": true}
		if tool == "log_query" {
			params["sql"] = "SELECT count(*) FROM logs WHERE level='ERROR'"
		}
		got, e := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: params})
		if e != nil {
			t.Fatal(e)
		}
		if got.IsError || len(got.Content) != 1 || got.StructuredContent != nil {
			t.Fatal(got)
		}
		var r result
		if e = json.Unmarshal([]byte(got.Content[0].(*mcp.TextContent).Text), &r); e != nil || len(r.Files) != 1 {
			t.Fatal(e, r)
		}
		if tool == "log_query" {
			rows(t, r, []any{float64(1)})
		} else if r.Files[0].Stats.Lines != 1 {
			t.Fatal(r)
		}
	}
}
