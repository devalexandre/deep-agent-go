package deepagent

import (
	"fmt"
	"os"
	"strings"
	"time"

	agnoagent "github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/deep-agent-go/agent"
)

// Team is a group of deep agents that work together and remember the
// conversation. See NewTeam.
type Team = agent.Team

// TeamRun is one request to a team, for Team.RunWith.
type TeamRun = agent.TeamRun

// AgentActivity is what TeamRun.OnActivity receives.
type AgentActivity = agent.AgentActivity

// TeamMode is how the members of a team work together.
type TeamMode = agent.TeamMode

const (
	// TeamDispatch has a leader that sends tasks to the members, several at
	// the same time, until the request is done. It is the default.
	TeamDispatch = agent.TeamDispatch
	// TeamChain has the first member do the work and the others approve or
	// reject it. A rejection sends it back to the first.
	TeamChain = agent.TeamChain
)

// ErrNotApproved is returned by a chain whose work was still rejected in the
// last round.
var ErrNotApproved = agent.ErrNotApproved

// TeamConfig configures a team of deep agents.
type TeamConfig struct {
	// Name is the name of the team. Empty defaults to "Deep Team".
	Name        string
	Description string
	// Instructions apply to the whole team: the leader of a dispatch team, and
	// every member of a chain.
	Instructions []string
	// Members are the agents of the team, in order for a chain. Each needs its
	// own Name and a Role.
	Members []*DeepAgent
	// Mode is how they work together. Empty means TeamDispatch.
	Mode TeamMode

	// SessionID continues an earlier conversation with the team. Empty starts
	// a new one. Runs of the same session see the ones before.
	SessionID string

	// Model is the model of the leader of a dispatch team. Empty uses the
	// model of the first member; APIKey and ModelBaseURL apply only when it
	// is set.
	Model        string
	ModelBaseURL string
	APIKey       string

	// MaxConcurrency caps the tasks a dispatch team runs at the same time.
	// Zero means 4; use 1 to run them one after the other.
	MaxConcurrency int
	// MaxRounds is how many times a chain may do the work before it gives up
	// with ErrNotApproved. Zero means 3.
	MaxRounds int
	// MemberTimeout is how long a member may work on one task. Zero sets no
	// limit.
	MemberTimeout time.Duration
}

// NewTeam builds a team of deep agents. Close on the team closes its members.
func NewTeam(config TeamConfig) (*Team, error) {
	members := make([]*agent.DeepAgent, 0, len(config.Members))
	for i, member := range config.Members {
		if member == nil {
			return nil, fmt.Errorf("team member %d is nil", i+1)
		}
		members = append(members, member.agent)
	}
	apiKey := strings.TrimSpace(config.APIKey)
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("GINGA_API_KEY"))
	}
	return agent.NewTeam(agent.TeamConfig{
		Name:           config.Name,
		Description:    config.Description,
		Instructions:   config.Instructions,
		Members:        members,
		Mode:           config.Mode,
		SessionID:      config.SessionID,
		ModelID:        normalizeModel(config.Model),
		ModelBaseURL:   config.ModelBaseURL,
		APIKey:         apiKey,
		MaxConcurrency: config.MaxConcurrency,
		MaxRounds:      config.MaxRounds,
		MemberTimeout:  config.MemberTimeout,
	})
}

// AgnoAgent returns the deep agent as an Agno Go agent, to serve it with
// AgentOS (see the agentos package) or to use it in your own Agno Go code.
func (d *DeepAgent) AgnoAgent() (*agnoagent.Agent, error) {
	return d.agent.AgnoAgent()
}
