package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
	"github.com/modelcontextprotocol/go-sdk/extensions/skills"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type lookupIn struct {
	Name string `json:"name"`
}

// graphServer is an MCP server over HTTP with one tool, "lookup", and one
// skill, "navigate", published through the Skills extension.
func graphServer(t *testing.T) string {
	t.Helper()
	const root = "skill://navigate/"
	body := "---\nname: navigate\ndescription: Navigate the call graph\n---\nCall lookup first."
	entry := &skills.Skill{
		URI:         root + "SKILL.md",
		Frontmatter: skills.Frontmatter{"name": "navigate", "description": "Navigate the call graph"},
		Resources: skills.StaticResources(&skills.Resource{
			URI: root + "SKILL.md", Size: int64(len(body)),
			Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body))),
		}),
	}
	newServer := func(*http.Request) *mcp.Server {
		caps := &mcp.ServerCapabilities{}
		caps.AddExtension(skills.ExtensionID, nil)
		srv := mcp.NewServer(&mcp.Implementation{Name: "graph", Version: "1"}, &mcp.ServerOptions{Capabilities: caps})
		mcp.AddTool(srv, &mcp.Tool{Name: "lookup", Description: "Find a function"},
			func(_ context.Context, _ *mcp.CallToolRequest, in lookupIn) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "found " + in.Name}}}, nil, nil
			})
		srv.AddResource(&mcp.Resource{URI: root + "SKILL.md", Name: "SKILL.md"}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: root + "SKILL.md", Text: body}}}, nil
		})
		if err := skills.Add(srv, []*skills.Skill{entry}, nil); err != nil {
			t.Error(err)
		}
		return srv
	}
	httpSrv := httptest.NewServer(mcp.NewStreamableHTTPHandler(newServer, nil))
	t.Cleanup(httpSrv.Close)
	return httpSrv.URL
}

type cityParams struct {
	City string `json:"city" description:"the city" required:"true"`
}

func weatherTool() *toolkit.Toolkit {
	tk := toolkit.NewToolkit()
	tk.Name = "Weather"
	tk.Description = "Weather of a city"
	tk.Register("Today", "Weather today", &tk, func(p cityParams) (string, error) { return p.City + ": sunny", nil }, cityParams{})
	return &tk
}

func toolNamed(tools []toolkit.Tool, name string) toolkit.Tool {
	for _, tool := range tools {
		if tool.GetName() == name {
			return tool
		}
	}
	return nil
}

func TestAgentsGetToolsAndMCPServers(t *testing.T) {
	url := graphServer(t)
	deep, err := NewDeepAgentWithConfig(DeepAgentConfig{
		ModelID:        "ollama:llama3.1:8b",
		SkipModelCheck: true,
		DisableShell:   true,
		Workspace:      t.TempDir(),
		Tools:          []toolkit.Tool{weatherTool()},
		MCPServers:     []MCPServer{{Name: "graph", URL: url, Skills: true}},
	})
	if err != nil {
		t.Fatal(err)
	}

	if toolNamed(deep.toolset, "Weather") == nil {
		t.Fatal("the caller's tool is not in the toolset")
	}
	graph := toolNamed(deep.toolset, "graph")
	if graph == nil {
		t.Fatal("the MCP server's tools are not in the toolset")
	}
	out, err := graph.Execute("lookup", json.RawMessage(`{"name":"ParseConfig"}`))
	if err != nil || !strings.Contains(fmt.Sprint(out), "found ParseConfig") {
		t.Fatalf("calling the MCP tool: out=%v err=%v", out, err)
	}
	if !slices.Contains(deep.chatSkills, "graph:navigate") {
		t.Fatalf("the server's skill is not given to the agents: %v", deep.chatSkills)
	}

	if err := deep.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := graph.Execute("lookup", json.RawMessage(`{"name":"x"}`)); err == nil {
		t.Fatal("the MCP tool still answers after Close")
	}
}

func TestMCPSkillsAreOptIn(t *testing.T) {
	deep, err := NewDeepAgentWithConfig(DeepAgentConfig{
		ModelID: "ollama:llama3.1:8b", SkipModelCheck: true, DisableShell: true, Workspace: t.TempDir(),
		MCPServers: []MCPServer{{Name: "graph", URL: graphServer(t)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer deep.Close()
	if slices.Contains(deep.chatSkills, "graph:navigate") {
		t.Fatal("a server's skills were loaded without Skills set")
	}
}

func TestToolNamesMustBeUnique(t *testing.T) {
	_, err := NewDeepAgentWithConfig(DeepAgentConfig{
		ModelID: "ollama:llama3.1:8b", SkipModelCheck: true, DisableShell: true, Workspace: t.TempDir(),
		Tools:      []toolkit.Tool{weatherTool()},
		MCPServers: []MCPServer{{Name: "Weather", URL: graphServer(t)}},
	})
	if err == nil || !strings.Contains(err.Error(), `named "Weather"`) {
		t.Fatalf("err = %v", err)
	}
}

func TestAnUnreachableMCPServerFailsCreation(t *testing.T) {
	_, err := NewDeepAgentWithConfig(DeepAgentConfig{
		ModelID: "ollama:llama3.1:8b", SkipModelCheck: true, DisableShell: true, Workspace: t.TempDir(),
		MCPServers: []MCPServer{{Name: "down", URL: "http://127.0.0.1:1/mcp"}},
	})
	if err == nil || !strings.Contains(err.Error(), "MCP server down") {
		t.Fatalf("err = %v", err)
	}
	_, err = NewDeepAgentWithConfig(DeepAgentConfig{
		ModelID: "ollama:llama3.1:8b", SkipModelCheck: true, DisableShell: true,
		MCPServers: []MCPServer{{Name: "both", URL: "http://x", Command: "y"}},
	})
	if err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("err = %v", err)
	}
}

// When started with DEEP_AGENT_TEST_MCP=1, the test binary is an MCP server
// over stdio with the "lookup" tool, for TestAnMCPServerCanBeACommand.
func init() {
	if os.Getenv("DEEP_AGENT_TEST_MCP") != "1" {
		return
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "stdio", Version: "1"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "lookup", Description: "Find a function"},
		func(_ context.Context, _ *mcp.CallToolRequest, in lookupIn) (*mcp.CallToolResult, any, error) {
			wd, _ := os.Getwd()
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "found " + in.Name + " in " + wd}}}, nil, nil
		})
	_ = srv.Run(context.Background(), &mcp.StdioTransport{})
	os.Exit(0)
}

func TestAnMCPServerCanBeACommand(t *testing.T) {
	workspace := t.TempDir()
	deep, err := NewDeepAgentWithConfig(DeepAgentConfig{
		ModelID: "ollama:llama3.1:8b", SkipModelCheck: true, DisableShell: true, Workspace: workspace,
		MCPServers: []MCPServer{{Name: "graph", Command: os.Args[0], Env: []string{"DEEP_AGENT_TEST_MCP=1"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer deep.Close()
	out, err := toolNamed(deep.toolset, "graph").Execute("lookup", json.RawMessage(`{"name":"Run"}`))
	if err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(workspace)
	if got := fmt.Sprint(out); !strings.Contains(got, "found Run") || !(strings.Contains(got, workspace) || strings.Contains(got, real)) {
		t.Fatalf("the command should run in the workspace: %s", got)
	}
}
