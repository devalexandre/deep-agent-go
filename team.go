package deepagent

import (
	"fmt"
	"os"
	"strings"
	"time"

	agnoagent "github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/deep-agent-go/agent"
)

// Team is a group of deep agents with a leader. See NewTeam.
type Team = agent.Team

// TeamMode is how the members of a team work together.
type TeamMode = agent.TeamMode

const (
	// TeamCoordinate has the leader split the task among the members and
	// write the answer from their results. It is the default.
	TeamCoordinate = agent.TeamCoordinate
	// TeamRoute has the leader pick one member, whose answer is the answer.
	TeamRoute = agent.TeamRoute
	// TeamCollaborate gives every member the whole task, and the leader
	// writes one answer from theirs.
	TeamCollaborate = agent.TeamCollaborate
)

// TeamConfig configures a team of deep agents.
type TeamConfig struct {
	// Name is the name of the team. Empty defaults to "Deep Team".
	Name        string
	Description string
	// Instructions guide the leader, not the members.
	Instructions []string
	// Members are the agents of the team. Each needs its own Name and a Role.
	Members []*DeepAgent
	// Mode is how they work together. Empty means TeamCoordinate.
	Mode TeamMode

	// Model is the model of the leader. Empty uses the model of the first
	// member; APIKey and ModelBaseURL apply only when it is set.
	Model        string
	ModelBaseURL string
	APIKey       string

	// Parallel runs at the same time the members whose tasks do not depend on
	// each other. Members that share a workspace see each other's edits, so
	// use it for members that only read, or give each its own workspace.
	Parallel bool
	// MaxConcurrency caps the members running at the same time with
	// Parallel. Zero sets no cap.
	MaxConcurrency int
	// MemberTimeout is how long a member may work on its task, in the
	// coordinate and collaborate modes. Zero sets no limit.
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
		ModelID:        normalizeModel(config.Model),
		ModelBaseURL:   config.ModelBaseURL,
		APIKey:         apiKey,
		Parallel:       config.Parallel,
		MaxConcurrency: config.MaxConcurrency,
		MemberTimeout:  config.MemberTimeout,
	})
}

// AgnoAgent returns the deep agent as an Agno Go agent, to serve it with
// AgentOS (see the agentos package) or to use it in your own Agno Go code.
func (d *DeepAgent) AgnoAgent() (*agnoagent.Agent, error) {
	return d.agent.AgnoAgent()
}
