package agentos

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	agnoos "github.com/devalexandre/agno-golang/agno/os"
	deepagent "github.com/devalexandre/deep-agent-go"
	"github.com/devalexandre/deep-agent-go/internal/modeltest"
)

const key = "secret"

func deepAgent(t *testing.T, model *modeltest.Server, name string) *deepagent.DeepAgent {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	a, err := deepagent.NewDeepAgent(deepagent.DeepAgentConfig{
		Model: "openai-like:fake", ModelBaseURL: model.URL, APIKey: "k",
		Workspace: t.TempDir(), Name: name, Role: "answers",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a
}

func post(t *testing.T, url, token string, body map[string]any) (int, string) {
	t.Helper()
	data, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

func TestServesAgentsAndTeams(t *testing.T) {
	model := modeltest.New(t, func(r modeltest.Request) modeltest.Reply {
		return modeltest.Reply{Text: "hello from the model"}
	})
	coder := deepAgent(t, model, "Coder")
	team, err := deepagent.NewTeam(deepagent.TeamConfig{Name: "Squad", Members: []*deepagent.DeepAgent{coder}})
	if err != nil {
		t.Fatal(err)
	}
	server, err := New(Config{Agents: []Agent{coder, team}, SecurityKey: key})
	if err != nil {
		t.Fatal(err)
	}
	if server.Addr() != "127.0.0.1:7777" {
		t.Fatalf("addr = %s", server.Addr())
	}
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()

	for _, token := range []string{"", "wrong"} {
		if code, _ := post(t, srv.URL+"/agents/Coder/runs", token, map[string]any{"message": "hi"}); code != http.StatusUnauthorized {
			t.Fatalf("token %q: status %d", token, code)
		}
	}
	if len(model.Requests()) != 0 {
		t.Fatal("a call without the key reached the model")
	}

	for _, stream := range []bool{false, true} {
		for _, path := range []string{"/agents/Coder/runs", "/agents/Squad/runs"} {
			code, out := post(t, srv.URL+path, key, map[string]any{"message": "hi", "stream": stream})
			if code != http.StatusOK || !strings.Contains(out, "hello from the model") {
				t.Fatalf("%s stream=%v: %d %s", path, stream, code, out)
			}
		}
	}
}

func TestSessionsAreRememberedAndSeparate(t *testing.T) {
	model := modeltest.New(t, func(modeltest.Request) modeltest.Reply { return modeltest.Reply{Text: "ok"} })
	coder := deepAgent(t, model, "Coder")
	team, err := deepagent.NewTeam(deepagent.TeamConfig{Name: "Squad", Members: []*deepagent.DeepAgent{coder}})
	if err != nil {
		t.Fatal(err)
	}
	server, err := New(Config{Agents: []Agent{coder, team}, SecurityKey: key})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	for _, name := range []string{"Coder", "Squad"} {
		before := len(model.Requests())
		for _, run := range [][2]string{{"1", "my name is Ana"}, {"1", "who am I"}, {"2", "and me"}} {
			if code, out := post(t, srv.URL+"/agents/"+name+"/runs", key, map[string]any{"message": run[1], "session_id": name + run[0], "stream": false}); code != http.StatusOK {
				t.Fatalf("%d %s", code, out)
			}
		}
		asked := model.Requests()[before:]
		if len(asked) != 3 {
			t.Fatalf("%s: model calls = %d", name, len(asked))
		}
		if !strings.Contains(asked[1].Conversation, "my name is Ana") {
			t.Fatalf("%s forgot the session: %s", name, asked[1].Conversation)
		}
		if strings.Contains(asked[2].Conversation+asked[2].System, "my name is Ana") {
			t.Fatalf("%s: one session sees another", name)
		}
	}
}

func TestServeStopsWithTheContextAndCancelsRuns(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	model := modeltest.New(t, func(r modeltest.Request) modeltest.Reply {
		cancel()
		select {
		case <-r.HTTP.Context().Done():
		case <-time.After(10 * time.Second):
			t.Error("the run was not cancelled")
		}
		return modeltest.Reply{Text: "late"}
	})
	server, err := New(Config{Agents: []Agent{deepAgent(t, model, "Coder")}, SecurityKey: key})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx, listener) }()
	post(t, "http://"+listener.Addr().String()+"/agents/Coder/runs", key, map[string]any{"message": "hi", "stream": false})
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not stop")
	}
}

func TestConfigErrors(t *testing.T) {
	t.Setenv(SecurityKeyEnv, "")
	model := modeltest.New(t, func(modeltest.Request) modeltest.Reply { return modeltest.Reply{} })
	a := deepAgent(t, model, "Coder")
	for want, config := range map[string]Config{
		"nothing to serve": {SecurityKey: key},
		"security key":     {Agents: []Agent{a}},
		"named \"Coder\"":  {Agents: []Agent{a, a}, SecurityKey: key},
		"key is required": {Agents: []Agent{a}, SecurityKey: key, Configure: func(o *agnoos.AgentOSOptions) {
			o.Settings.SecurityKey = ""
		}},
	} {
		if _, err := New(config); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want an error with %q, got %v", want, err)
		}
	}
	t.Setenv(SecurityKeyEnv, key)
	if _, err := New(Config{Agents: []Agent{a}}); err != nil {
		t.Errorf("the key from the environment was not used: %v", err)
	}
}

// AgentOS is optional: the SDK must not pull in the HTTP server.
func TestSDKDoesNotLinkAgentOS(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "github.com/devalexandre/deep-agent-go").Output()
	if err != nil {
		t.Skipf("go list: %v", err)
	}
	for _, dep := range strings.Fields(string(out)) {
		if dep == "github.com/gin-gonic/gin" || dep == "github.com/devalexandre/agno-golang/agno/os" {
			t.Errorf("the SDK imports %s", dep)
		}
	}
}
