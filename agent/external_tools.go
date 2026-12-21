package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/devalexandre/agno-golang/agno/skill"
	agnomcp "github.com/devalexandre/agno-golang/agno/tools/mcp"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
	"github.com/devalexandre/deep-agent-go/guard"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCPServer is an MCP server whose tools the agents can call. Set Command to
// start a local server that talks over stdin and stdout, or URL to reach one
// over streamable HTTP.
type MCPServer struct {
	// Name prefixes the server's tools, so give each server its own.
	Name string
	// Command is the program to start, for example "gograph". Args are its
	// arguments, and Env is added to the environment it inherits.
	Command string
	Args    []string
	Env     []string
	// Dir is where the command runs. Empty means the workspace.
	Dir string
	// URL is the endpoint of a server over HTTP, used instead of Command.
	URL string
	// Timeout bounds the connection and the listing of the tools. Zero means
	// 30 seconds.
	Timeout time.Duration
	// Skills loads the skills the server publishes through the MCP Skills
	// extension and gives them to every agent, named "<Name>:<skill>". Only
	// use it with servers you trust: their skills become instructions.
	Skills bool
}

// connectMCP starts or reaches each server and lists its tools. On an error
// the servers connected so far are closed.
func connectMCP(servers []MCPServer, workspace string) ([]*agnomcp.MCPTool, error) {
	var connected []*agnomcp.MCPTool
	fail := func(err error) ([]*agnomcp.MCPTool, error) {
		closeMCP(connected)
		return nil, err
	}
	for _, server := range servers {
		tool, err := connectOne(server, workspace)
		if err != nil {
			return fail(err)
		}
		connected = append(connected, tool)
	}
	return connected, nil
}

func connectOne(server MCPServer, workspace string) (*agnomcp.MCPTool, error) {
	name := strings.TrimSpace(server.Name)
	if name == "" {
		return nil, errors.New("MCP server: Name is required")
	}
	var transport mcp.Transport
	switch {
	case server.URL != "" && server.Command != "":
		return nil, fmt.Errorf("MCP server %s: set Command or URL, not both", name)
	case server.URL != "":
		transport = &mcp.StreamableClientTransport{Endpoint: server.URL}
	case server.Command != "":
		cmd := exec.Command(server.Command, server.Args...)
		cmd.Dir = server.Dir
		if cmd.Dir == "" {
			cmd.Dir = workspace
		}
		cmd.Env = append(os.Environ(), server.Env...)
		cmd.Stderr = os.Stderr
		transport = &mcp.CommandTransport{Command: cmd}
	default:
		return nil, fmt.Errorf("MCP server %s: set Command or URL", name)
	}

	tool, err := agnomcp.NewMCPToolWithTransport(name, transport)
	if err != nil {
		return nil, fmt.Errorf("MCP server %s: %w", name, err)
	}
	timeout := server.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	// The session outlives the connection call, so it gets no deadline of
	// its own; a server that does not answer in time is closed instead.
	done := make(chan error, 1)
	go func() { done <- tool.Connect(context.Background()) }()
	select {
	case err = <-done:
	case <-time.After(timeout):
		_ = tool.Close()
		err = fmt.Errorf("no answer within %s", timeout)
	}
	if err != nil {
		_ = tool.Close()
		return nil, fmt.Errorf("MCP server %s: %w", name, err)
	}
	return tool, nil
}

// mcpSkills returns a loader for the skills of each server that has Skills
// set, and the names of those skills, so every agent can use them. servers
// and tools are in the same order.
func mcpSkills(servers []MCPServer, tools []*agnomcp.MCPTool) ([]skill.SkillLoader, []string, error) {
	var loaders []skill.SkillLoader
	var names []string
	for i, server := range servers {
		if !server.Skills {
			continue
		}
		loader := tools[i].Skills()
		found, err := loader.Load()
		if err != nil {
			return nil, nil, fmt.Errorf("MCP server %s: load skills: %w", server.Name, err)
		}
		for _, s := range found {
			names = append(names, s.Name)
		}
		loaders = append(loaders, loader)
	}
	return loaders, names, nil
}

func closeMCP(tools []*agnomcp.MCPTool) error {
	var errs []error
	for _, tool := range tools {
		if err := tool.Close(); err != nil {
			errs = append(errs, fmt.Errorf("MCP server %s: %w", tool.GetName(), err))
		}
	}
	return errors.Join(errs...)
}

// externalTools adds the caller's tools and the MCP tools to the toolset.
// Each goes through the data gate, like the shell, so a call that changes
// data in a database still asks first. Tool names must stay unique, since
// providers such as Anthropic reject a repeated name.
func externalTools(toolset []toolkit.Tool, extra []toolkit.Tool, servers []*agnomcp.MCPTool, gate *guard.Gate) ([]toolkit.Tool, error) {
	names := make(map[string]bool, len(toolset))
	for _, tool := range toolset {
		names[tool.GetName()] = true
	}
	add := func(tool toolkit.Tool) error {
		if tool == nil {
			return errors.New("a tool in Tools is nil")
		}
		name := tool.GetName()
		if names[name] {
			return fmt.Errorf("two tools are named %q; give each tool its own name", name)
		}
		names[name] = true
		toolset = append(toolset, gate.Wrap(tool))
		return nil
	}
	for _, tool := range extra {
		if err := add(tool); err != nil {
			return nil, err
		}
	}
	for _, tool := range servers {
		if err := add(tool); err != nil {
			return nil, err
		}
	}
	return toolset, nil
}
