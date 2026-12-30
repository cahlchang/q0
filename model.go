package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type provider struct {
	name, model, endpoint string
}
type summary struct {
	Model  string `json:"model"`
	Text   string `json:"text"`
	Cached bool   `json:"cached,omitempty"`
}

func (v summary) attribution() string {
	if v.Cached {
		return v.Model + " cached"
	}
	return v.Model
}

func prompt(files []report) string {
	// This DTO deliberately has no paths, column names, user SQL or log values.
	type rollup struct {
		Files, Lines, Issues, Timed int64
		Levels                      map[string]int64
		Shape                       string
	}
	data := make(map[string]*rollup)
	for _, f := range files {
		group := data[f.Format]
		if group == nil {
			group = &rollup{Levels: map[string]int64{}, Shape: f.Stats.Shape}
			data[f.Format] = group
		}
		group.Files++
		group.Lines += f.Stats.Lines
		group.Issues += f.Stats.Issues
		group.Timed += f.Stats.Timestamps
		for k, n := range f.Stats.Levels {
			group.Levels[k] += n
		}
	}
	b, _ := json.Marshal(data)
	return "匿名化したテキストの集計です。形式の推定、異常の件数と次に絞り込む条件を日本語で3行以内に。Shape の x は文字列、9 は数字、Timed は時刻付き行数、Issues は解析できない行数です。原因や列名を推測で断定しないでください。\n" + string(b)
}

func (p provider) generate(ctx context.Context, msg string) (summary, error) {
	switch p.name {
	case "haiku", "local":
		return p.chat(ctx, msg)
	default:
		return summary{}, errors.New("model summaries disabled")
	}
}

func (s *store) explain(ctx context.Context, msg string) (*summary, error) {
	s.summaries.Lock()
	defer s.summaries.Unlock()
	p := s.model
	var sel selection
	if p.name == "embedded" {
		var err error
		sel, err = selected()
		if err != nil {
			return nil, err
		}
		p.model = "b13000-v1:" + sel.SHA
	}
	key := "summary:" + digest(s.dir, p.name, p.model, p.endpoint, msg)
	var out summary
	raw, err := s.get(ctx, key, &out)
	if err != nil {
		return nil, err
	}
	if raw != nil {
		out.Cached = true
		if _, err = s.db.ExecContext(ctx, "UPDATE cache SET seen=? WHERE k=?", time.Now().Unix(), key); err != nil {
			return nil, err
		}
		return &out, nil
	}
	if p.name == "embedded" {
		out, err = embeddedSummary(ctx, sel, msg)
	} else {
		out, err = p.generate(ctx, msg)
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(out.Text) == "" {
		return nil, errors.New("model returned no text")
	}
	if err = s.commit(ctx, []change{{key: key, value: out}}); err != nil {
		return nil, err
	}
	return &out, nil
}

func (p provider) validate() error {
	switch p.name {
	case "embedded":
		if p.endpoint != "" || p.model != "" {
			return errors.New("use q0 model use FILE.gguf for embedded models")
		}
	case "off":
		if p.endpoint != "" || p.model != "" {
			return errors.New("provider off does not accept an endpoint or model")
		}
	case "haiku":
		if p.endpoint != "" || !strings.HasPrefix(p.model, "claude-haiku-") {
			return errors.New("haiku requires a Claude Haiku model and the standard endpoint")
		}
	case "local":
		u, e := url.Parse(p.endpoint)
		if e != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !net.ParseIP(u.Hostname()).IsLoopback() || u.Port() == "" || u.Path != "/v1" {
			return errors.New("local requires an explicit loopback URL such as http://127.0.0.1:1234/v1")
		}
		if p.model == "" {
			return errors.New("local requires -model")
		}
	default:
		return errors.New("provider must be embedded, off, local or haiku")
	}
	return nil
}

func (p provider) chat(ctx context.Context, msg string) (summary, error) {
	if p.name != "haiku" && p.name != "local" {
		return summary{}, errors.New("chat provider disabled")
	}
	if err := p.validate(); err != nil {
		return summary{}, err
	}
	endpoint := p.endpoint + "/chat/completions"
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if p.name == "haiku" {
		endpoint = "https://api.anthropic.com/v1/messages"
	} else {
		transport.Proxy = nil
	}
	defer transport.CloseIdleConnections()
	body, err := json.Marshal(map[string]any{"model": p.model, "max_tokens": 384, "messages": []map[string]string{{"role": "user", "content": msg}}})
	if err != nil {
		return summary{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return summary{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if p.name == "haiku" {
		key := os.Getenv("ANTHROPIC_API_KEY")
		if key == "" {
			return summary{}, errors.New("ANTHROPIC_API_KEY is missing")
		}
		req.Header.Set("x-api-key", key)
		req.Header.Set("anthropic-version", "2023-06-01")
	} else if token := os.Getenv("LOGSQL_LOCAL_TOKEN"); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Transport: transport, Timeout: 90 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return summary{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return summary{}, fmt.Errorf("%s returned HTTP %d", p.name, res.StatusCode)
	}
	return decodeChat(p, res.Body)
}

func decodeChat(p provider, body io.Reader) (summary, error) {
	var reply struct {
		Content []struct{ Type, Text string }
		Choices []struct{ Message struct{ Content string } }
	}
	if e := json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&reply); e != nil {
		return summary{}, e
	}
	out := summary{Model: p.model}
	if p.name == "haiku" {
		for _, b := range reply.Content {
			if b.Type == "text" {
				out.Text += b.Text
			}
		}
	} else if len(reply.Choices) > 0 {
		out.Text = reply.Choices[0].Message.Content
	}
	if strings.TrimSpace(out.Text) == "" {
		return summary{}, errors.New("missing model response text")
	}
	return out, nil
}
