package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	agnoagent "github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/models"
	agnoteam "github.com/devalexandre/agno-golang/agno/team"
)

// TeamMode is how the members of a team work together.
type TeamMode = agnoteam.TeamMode

const (
	// TeamCoordinate has the leader split the task among the members and
	// write the answer from their results. It is the default.
	TeamCoordinate = agnoteam.CoordinateMode
	// TeamRoute has the leader pick one member, whose answer is the answer.
	TeamRoute = agnoteam.RouteMode
	// TeamCollaborate gives every member the whole task, and the leader
	// writes one answer from theirs.
	TeamCollaborate = agnoteam.CollaborateMode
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

	// ModelID is the model of the leader. Empty uses the model of the first
	// member; the other fields of this group apply only when it is set.
	ModelID         string
	ModelBaseURL    string
	APIKey          string
	ContextTokens   int
	MaxOutputTokens int
	SkipModelCheck  bool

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

// Team is a group of deep agents with a leader.
type Team struct {
	team    *agnoteam.Team
	members []*DeepAgent
}

// NewTeam builds a team. The members keep working on their own as well.
func NewTeam(config TeamConfig) (*Team, error) {
	name := strings.TrimSpace(config.Name)
	if name == "" {
		name = "Deep Team"
	}
	if len(config.Members) == 0 {
		return nil, fmt.Errorf("team %q has no members", name)
	}
	switch config.Mode {
	case "", TeamCoordinate, TeamRoute, TeamCollaborate:
	default:
		return nil, fmt.Errorf("team %q: unknown mode %q; use %q, %q or %q", name, config.Mode, TeamCoordinate, TeamRoute, TeamCollaborate)
	}

	members := make([]*agnoagent.Agent, 0, len(config.Members))
	names := make(map[string]bool, len(config.Members))
	for i, member := range config.Members {
		if member == nil {
			return nil, fmt.Errorf("team %q: member %d is nil", name, i+1)
		}
		// The leader picks members by name and role.
		key := strings.ToLower(member.chatName)
		if names[key] {
			return nil, fmt.Errorf("team %q: two members are named %q; give each its own Name", name, member.chatName)
		}
		names[key] = true
		if strings.TrimSpace(member.config.Role) == "" {
			return nil, fmt.Errorf("team %q: member %q has no Role; the leader needs it to assign work", name, member.chatName)
		}
		if err := member.requireSingleAgent(); err != nil {
			return nil, fmt.Errorf("team %q: %w", name, err)
		}
		members = append(members, member.lead)
	}

	leader := config.Members[0].model
	if strings.TrimSpace(config.ModelID) != "" {
		model, _, err := newModel(DeepAgentConfig{
			ModelID:         config.ModelID,
			ModelBaseURL:    config.ModelBaseURL,
			APIKey:          config.APIKey,
			ContextTokens:   config.ContextTokens,
			MaxOutputTokens: config.MaxOutputTokens,
			SkipModelCheck:  config.SkipModelCheck,
		})
		if err != nil {
			return nil, fmt.Errorf("team %q: leader model: %w", name, err)
		}
		leader = model
	}

	return &Team{
		members: append([]*DeepAgent(nil), config.Members...),
		team: agnoteam.NewTeam(agnoteam.TeamConfig{
			Context:        context.Background(),
			Name:           name,
			Description:    config.Description,
			Instructions:   config.Instructions,
			Model:          leader,
			Members:        members,
			Mode:           config.Mode,
			Async:          config.Parallel,
			MaxConcurrency: config.MaxConcurrency,
			MemberTimeout:  config.MemberTimeout,
			Markdown:       true,
		}),
	}, nil
}

// Name returns the name of the team.
func (t *Team) Name() string {
	return t.team.GetName()
}

// Run gives the team one task and returns its answer.
func (t *Team) Run(ctx context.Context, task string) (string, error) {
	return t.run(ctx, task)
}

// RunWithActivity is Run, reporting the tool calls and plan changes of each
// member. The calls to activity never overlap, also with Parallel. A member
// reports to one run at a time, so do not overlap runs that need it.
func (t *Team) RunWithActivity(ctx context.Context, task string, activity func(member string, activity AgentActivity)) (string, error) {
	if activity != nil {
		var mu sync.Mutex
		for _, member := range t.members {
			member.setActivity(func(a AgentActivity) {
				mu.Lock()
				defer mu.Unlock()
				activity(member.chatName, a)
			})
			defer member.setActivity(nil)
		}
	}
	return t.run(ctx, task)
}

// RunStream is Run, also giving the answer to fn while it is written. An error
// from fn stops the run.
func (t *Team) RunStream(ctx context.Context, task string, fn func(chunk string) error) (string, error) {
	if fn == nil {
		return t.run(ctx, task)
	}
	var answer strings.Builder
	task, ctx, err := checkTeamTask(ctx, task)
	if err != nil {
		return "", err
	}
	err = t.team.RunStreamWithOptions(task, func(chunk []byte) error {
		answer.Write(chunk)
		return fn(string(chunk))
	}, agnoteam.WithContext(ctx))
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	if err != nil {
		return "", err
	}
	return answer.String(), nil
}

func (t *Team) run(ctx context.Context, task string) (string, error) {
	task, ctx, err := checkTeamTask(ctx, task)
	if err != nil {
		return "", err
	}
	resp, err := t.team.RunWithOptions(task, agnoteam.WithContext(ctx))
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	if err != nil {
		return "", err
	}
	if resp.Status == models.RunStatusPaused {
		return "", fmt.Errorf("team %q paused: a member called a tool that waits for a person", t.Name())
	}
	return strings.TrimSpace(resp.TextContent), nil
}

func checkTeamTask(ctx context.Context, task string) (string, context.Context, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	task = strings.TrimSpace(task)
	if task == "" {
		return "", ctx, errors.New("team task cannot be empty")
	}
	return task, ctx, nil
}

// AgnoTeam returns the team as an Agno Go team, to serve it with AgentOS or to
// use it in your own Agno Go code.
func (t *Team) AgnoTeam() *agnoteam.Team {
	return t.team
}

// Close closes every member; see DeepAgent.Close.
func (t *Team) Close() error {
	var errs []error
	for _, member := range t.members {
		errs = append(errs, member.Close())
	}
	return errors.Join(errs...)
}
