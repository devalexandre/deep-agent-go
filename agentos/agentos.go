// Package agentos serves deep agents and teams over HTTP with the AgentOS of
// Agno Go, for os.agno.com or any client of its API.
//
// It is optional: a program that does not import this package does not link
// the HTTP server.
package agentos

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	agnoagent "github.com/devalexandre/agno-golang/agno/agent"
	agnoos "github.com/devalexandre/agno-golang/agno/os"
	agnoteam "github.com/devalexandre/agno-golang/agno/team"
)

const (
	// DefaultHost only accepts connections from this machine.
	DefaultHost = "127.0.0.1"
	// DefaultPort is the port of AgentOS.
	DefaultPort = 7777
	// SecurityKeyEnv is read when Config.SecurityKey is empty.
	SecurityKeyEnv = "OS_SECURITY_KEY"

	shutdownTimeout = 5 * time.Second
)

// Agent is a deep agent, from the deepagent or the agent package.
type Agent interface {
	AgnoAgent() (*agnoagent.Agent, error)
}

// Team is a team of deep agents, from the deepagent or the agent package.
type Team interface {
	AgnoTeam() *agnoteam.Team
}

// Config configures the server.
type Config struct {
	// ID identifies this AgentOS. Empty defaults to "deep-agent-go".
	ID          string
	Name        string
	Description string

	// Agents and Teams are what is served. A member of a team is only served
	// on its own when it is in Agents too. Names must be unique.
	Agents []Agent
	Teams  []Team

	// Host and Port are the address of ListenAndServe. They default to
	// DefaultHost and DefaultPort.
	Host string
	Port int

	// SecurityKey is the bearer token clients send. Empty reads
	// OS_SECURITY_KEY. It is required: whoever can call the server can have
	// the agents edit files and, with the shell on, run commands.
	SecurityKey string
	// AllowedOrigins are browser origins allowed next to the ones of Agno.
	AllowedOrigins []string

	// Configure changes the AgentOS options before the server is built, for
	// what has no field here: a database for the sessions, JWT, MCP, A2A.
	Configure func(*agnoos.AgentOSOptions)
}

// Server serves deep agents and teams with AgentOS.
type Server struct {
	os      *agnoos.AgentOS
	handler http.Handler
	addr    string
}

// New builds the server. It does not listen yet.
func New(config Config) (*Server, error) {
	if len(config.Agents)+len(config.Teams) == 0 {
		return nil, errors.New("agentos: nothing to serve; set Agents or Teams")
	}

	agents := make([]*agnoagent.Agent, 0, len(config.Agents))
	names := map[string]bool{}
	for i, a := range config.Agents {
		if a == nil {
			return nil, fmt.Errorf("agentos: agent %d is nil", i+1)
		}
		served, err := a.AgnoAgent()
		if err != nil {
			return nil, fmt.Errorf("agentos: %w", err)
		}
		if names[served.GetName()] {
			return nil, fmt.Errorf("agentos: two agents are named %q; give each its own Name", served.GetName())
		}
		names[served.GetName()] = true
		agents = append(agents, served)
	}
	teams := make([]*agnoteam.Team, 0, len(config.Teams))
	names = map[string]bool{}
	for i, t := range config.Teams {
		if t == nil {
			return nil, fmt.Errorf("agentos: team %d is nil", i+1)
		}
		served := t.AgnoTeam()
		if names[served.GetName()] {
			return nil, fmt.Errorf("agentos: two teams are named %q; give each its own Name", served.GetName())
		}
		names[served.GetName()] = true
		teams = append(teams, served)
	}

	id := orDefault(config.ID, "deep-agent-go")
	name := orDefault(config.Name, id)
	port := config.Port
	if port == 0 {
		port = DefaultPort
	}
	options := agnoos.AgentOSOptions{
		OSID:        id,
		Name:        &name,
		Description: &config.Description,
		Agents:      agents,
		Teams:       teams,
		Settings: &agnoos.AgentOSSettings{
			Host:               orDefault(config.Host, DefaultHost),
			Port:               port,
			LogLevel:           "info",
			EnableCORS:         true,
			SecurityKey:        orDefault(config.SecurityKey, strings.TrimSpace(os.Getenv(SecurityKeyEnv))),
			CORSAllowedOrigins: config.AllowedOrigins,
		},
	}
	if config.Configure != nil {
		config.Configure(&options)
	}
	// Checked after Configure, and also with JWT: the websocket of AgentOS is
	// open without a key.
	if options.Settings == nil || strings.TrimSpace(options.Settings.SecurityKey) == "" {
		return nil, fmt.Errorf("agentos: a security key is required; set SecurityKey or %s", SecurityKeyEnv)
	}

	agentOS, err := agnoos.NewAgentOS(options)
	if err != nil {
		return nil, fmt.Errorf("agentos: %w", err)
	}
	return &Server{
		os:      agentOS,
		handler: agentOS.GetApp(),
		addr:    net.JoinHostPort(options.Settings.Host, strconv.Itoa(options.Settings.Port)),
	}, nil
}

// Handler returns the HTTP handler, to mount it on a server of your own.
func (s *Server) Handler() http.Handler {
	return s.handler
}

// Addr returns the address ListenAndServe listens on.
func (s *Server) Addr() string {
	return s.addr
}

// ListenAndServe serves until ctx ends, then cancels the runs in progress and
// returns nil. The server cannot be started again. The agents stay open: call
// Close on them.
func (s *Server) ListenAndServe(ctx context.Context) error {
	listener, err := net.Listen("tcp", s.addr)
	if err != nil {
		return fmt.Errorf("agentos: %w", err)
	}
	return s.Serve(ctx, listener)
}

// Serve is ListenAndServe on a listener of your own, such as one with TLS.
func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	// No write timeout: a run streams its events for as long as it works.
	server := &http.Server{Handler: s.handler, ReadHeaderTimeout: 10 * time.Second}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()

	select {
	case err := <-served:
		_ = s.os.Shutdown()
		return fmt.Errorf("agentos: %w", err)
	case <-ctx.Done():
	}
	// Shutdown of AgentOS cancels the runs, so their requests can end.
	err := s.os.Shutdown()
	stopCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if stopErr := server.Shutdown(stopCtx); stopErr != nil {
		_ = server.Close()
		err = errors.Join(err, stopErr)
	}
	if err != nil {
		return fmt.Errorf("agentos: shutdown: %w", err)
	}
	return nil
}

func orDefault(value, def string) string {
	if value = strings.TrimSpace(value); value != "" {
		return value
	}
	return def
}
