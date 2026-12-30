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
	"github.com/devalexandre/agno-golang/agno/storage"
)

// TeamMode is how the members of a team work together.
type TeamMode string

const (
	// TeamDispatch has a leader that talks to the user and sends tasks to the
	// members, several at the same time when they are independent. It reads
	// their results and sends more work until the request is done. The default.
	TeamDispatch TeamMode = "dispatch"
	// TeamChain passes one task through the members in order. The first does
	// the work and each of the others approves or rejects it. A rejection
	// sends the task back to the first, with the reason, and the chain starts
	// again.
	TeamChain TeamMode = "chain"
)

const (
	defaultTeamRounds      = 3
	defaultTeamConcurrency = 4
	// teamHistoryRuns is how many earlier runs of a session a team sees.
	teamHistoryRuns = 10
)

// ErrNotApproved is returned by a chain whose work was still rejected in the
// last round. The answer comes with it: the work so far and the objections.
var ErrNotApproved = errors.New("the work was not approved")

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

	// ModelID is the model of the leader of a dispatch team. Empty uses the
	// model of the first member; the other fields of this group apply only
	// when it is set.
	ModelID         string
	ModelBaseURL    string
	APIKey          string
	ContextTokens   int
	MaxOutputTokens int
	SkipModelCheck  bool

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

// Team is a group of deep agents that work together and remember the
// conversation.
type Team struct {
	config    TeamConfig
	leader    models.AgnoModelInterface
	db        storage.DB
	sessionID string
	// learnMu lets one member at a time save to the brain.
	learnMu sync.Mutex
}

// NewTeam builds a team. The members keep working on their own as well.
func NewTeam(config TeamConfig) (*Team, error) {
	config.Name = strings.TrimSpace(config.Name)
	if config.Name == "" {
		config.Name = "Deep Team"
	}
	fail := func(format string, args ...any) (*Team, error) {
		return nil, fmt.Errorf("team %q: %w", config.Name, fmt.Errorf(format, args...))
	}
	if len(config.Members) == 0 {
		return fail("it has no members")
	}
	switch config.Mode {
	case "":
		config.Mode = TeamDispatch
	case TeamDispatch:
	case TeamChain:
		if len(config.Members) < 2 {
			return fail("a chain needs one member to do the work and at least one to approve it")
		}
	default:
		return fail("unknown mode %q; use %q or %q", config.Mode, TeamDispatch, TeamChain)
	}
	names := make(map[string]bool, len(config.Members))
	for i, member := range config.Members {
		if member == nil {
			return fail("member %d is nil", i+1)
		}
		key := strings.ToLower(member.chatName)
		if names[key] {
			return fail("two members are named %q; give each its own Name", member.chatName)
		}
		names[key] = true
		if strings.TrimSpace(member.config.Role) == "" {
			return fail("member %q has no Role; it says what the member is for", member.chatName)
		}
		if err := member.requireSingleAgent(); err != nil {
			return fail("%w", err)
		}
	}
	if config.MaxRounds <= 0 {
		config.MaxRounds = defaultTeamRounds
	}
	if config.MaxConcurrency <= 0 {
		config.MaxConcurrency = defaultTeamConcurrency
	}
	config.Members = append([]*DeepAgent(nil), config.Members...)

	first := config.Members[0]
	team := &Team{config: config, leader: first.model, db: first.sessionDB, sessionID: strings.TrimSpace(config.SessionID)}
	if team.sessionID == "" {
		team.sessionID = newSessionID()
	}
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
			return fail("leader model: %w", err)
		}
		team.leader = model
	}
	return team, nil
}

// Name returns the name of the team.
func (t *Team) Name() string { return t.config.Name }

// SessionID returns the session Run uses. Keep it to continue the conversation
// later, with TeamConfig.SessionID.
func (t *Team) SessionID() string { return t.sessionID }

// TeamRun is one request to a team, for RunWith.
type TeamRun struct {
	Task string
	// SessionID is the conversation the task belongs to. Empty uses the
	// session of the team.
	SessionID string
	// OnActivity reports what the members do: "member_start", "member_done",
	// "approved" and "rejected", besides the tool calls and plans of each.
	// Calls never overlap. Do not overlap runs of one team that set it: a
	// member reports its tool calls to one run at a time.
	OnActivity func(member string, activity AgentActivity)
	// OnText gets the answer while it is written. A chain writes it at once,
	// after the approval. An error stops the run.
	OnText func(chunk string) error
}

// Run gives the team a task and returns its answer. The team remembers the
// earlier runs, so a follow-up works. Ending ctx stops the members.
func (t *Team) Run(ctx context.Context, task string) (string, error) {
	return t.RunWith(ctx, TeamRun{Task: task})
}

// RunWith is Run with a session of its own and callbacks to follow the work.
func (t *Team) RunWith(ctx context.Context, run TeamRun) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	task := strings.TrimSpace(run.Task)
	if task == "" {
		return "", errors.New("team task cannot be empty")
	}
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	session := strings.TrimSpace(run.SessionID)
	if session == "" {
		session = t.sessionID
	}

	state := &teamRun{team: t, onActivity: run.OnActivity}
	if run.OnActivity != nil {
		for _, member := range t.config.Members {
			member.setActivity(func(a AgentActivity) { state.emit(member, a) })
			defer member.setActivity(nil)
		}
	}
	front, err := t.frontAgent(state)
	if err != nil {
		return "", err
	}
	opts := []interface{}{agnoagent.WithSessionID(session), agnoagent.WithContext(ctx)}
	var resp models.RunResponse
	if run.OnText != nil {
		resp, err = front.RunStreamWithResponse(task, func(chunk []byte) error { return run.OnText(string(chunk)) }, opts...)
	} else {
		resp, err = front.Run(task, opts...)
	}
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(resp.TextContent), state.outcome
}

// AgnoAgent returns the team as one Agno Go agent, to serve it with AgentOS or
// to use it in your own Agno Go code. It remembers the earlier runs of the
// session given with agnoagent.WithSessionID.
func (t *Team) AgnoAgent() (*agnoagent.Agent, error) {
	return t.frontAgent(nil)
}

// frontAgent is the agent the user talks to. Agno Go keeps its conversation,
// and the team is its model. state is nil for an agent that serves many runs.
func (t *Team) frontAgent(state *teamRun) (*agnoagent.Agent, error) {
	var roles []string
	for _, member := range t.config.Members {
		roles = append(roles, member.chatName+": "+member.config.Role)
	}
	description := t.config.Description
	if description == "" {
		description = "Team of " + strings.Join(roles, "; ")
	}
	return agnoagent.NewAgent(agnoagent.AgentConfig{
		Model:                &teamModel{team: t, state: state},
		Name:                 t.config.Name,
		Role:                 description,
		Description:          description,
		DB:                   t.db,
		AddHistoryToMessages: true,
		NumHistoryRuns:       teamHistoryRuns,
	})
}

// Close closes every member; see DeepAgent.Close.
func (t *Team) Close() error {
	var errs []error
	for _, member := range t.config.Members {
		errs = append(errs, member.Close())
	}
	return errors.Join(errs...)
}

// teamRun is one run of a team.
type teamRun struct {
	team       *Team
	mu         sync.Mutex
	onActivity func(string, AgentActivity)
	outcome    error
}

func (r *teamRun) emit(member *DeepAgent, activity AgentActivity) {
	if r.onActivity == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onActivity(member.chatName, activity)
}

// runMember runs a member on prompt. task is what the prompt is about, to
// look it up in the brain.
func (r *teamRun) runMember(ctx context.Context, member *DeepAgent, task, prompt string) (string, error) {
	if limit := r.team.config.MemberTimeout; limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, limit, fmt.Errorf("%s did not finish within %s", member.chatName, limit))
		defer cancel()
	}
	r.emit(member, AgentActivity{Type: "member_start", Summary: compactValue(task, 200)})
	answer, err := member.runLead(ctx, task, prompt)
	done := AgentActivity{Type: "member_done", Summary: "Finished", Result: answer}
	if err != nil {
		done.Summary, done.Error = "Failed", err.Error()
	}
	r.emit(member, done)
	return answer, err
}

// learn saves to the brain of a member what is worth keeping from the work.
func (r *teamRun) learn(ctx context.Context, member *DeepAgent, report string) {
	r.team.learnMu.Lock()
	defer r.team.learnMu.Unlock()
	member.learn(ctx, report)
}

// teamModel makes a team the model of an Agno Go agent. The agent brings the
// session history, the streaming and the cancellation, and AgentOS can serve
// it like any other.
type teamModel struct {
	team  *Team
	state *teamRun
}

func (m *teamModel) GetID() string { return m.team.leader.GetID() }

func (m *teamModel) run() *teamRun {
	if m.state != nil {
		return m.state
	}
	return &teamRun{team: m.team}
}

func (m *teamModel) Invoke(ctx context.Context, messages []models.Message, options ...models.Option) (*models.MessageResponse, error) {
	if m.team.config.Mode == TeamChain {
		answer, err := m.run().chain(ctx, messages)
		if err != nil {
			return nil, err
		}
		return &models.MessageResponse{Role: string(models.TypeAssistantRole), Content: answer, Model: m.GetID()}, nil
	}
	messages, options = m.run().dispatch(ctx, messages, options)
	return m.team.leader.Invoke(ctx, messages, options...)
}

func (m *teamModel) InvokeStream(ctx context.Context, messages []models.Message, options ...models.Option) error {
	if m.team.config.Mode == TeamChain {
		answer, err := m.run().chain(ctx, messages)
		if err != nil {
			return err
		}
		var call models.CallOptions
		for _, option := range options {
			option(&call)
		}
		if call.StreamingFunc == nil {
			return nil
		}
		return call.StreamingFunc(ctx, []byte(answer))
	}
	messages, options = m.run().dispatch(ctx, messages, options)
	return m.team.leader.InvokeStream(ctx, messages, options...)
}

func (m *teamModel) AInvoke(ctx context.Context, messages []models.Message, options ...models.Option) (<-chan *models.MessageResponse, <-chan error) {
	return async(func() (*models.MessageResponse, error) { return m.Invoke(ctx, messages, options...) })
}

func (m *teamModel) AInvokeStream(ctx context.Context, messages []models.Message, options ...models.Option) (<-chan *models.MessageResponse, <-chan error) {
	return async(func() (*models.MessageResponse, error) { return nil, m.InvokeStream(ctx, messages, options...) })
}

func async(fn func() (*models.MessageResponse, error)) (<-chan *models.MessageResponse, <-chan error) {
	responses, errs := make(chan *models.MessageResponse, 1), make(chan error, 1)
	go func() {
		defer close(responses)
		defer close(errs)
		resp, err := fn()
		if err != nil {
			errs <- err
			return
		}
		if resp != nil {
			responses <- resp
		}
	}()
	return responses, errs
}

// conversation splits the messages into the request and what was said before.
func conversation(messages []models.Message) (task, earlier string) {
	last := -1
	for i, m := range messages {
		if m.Role == models.TypeUserRole {
			last = i
		}
	}
	if last < 0 {
		return "", ""
	}
	var b strings.Builder
	for _, m := range messages[:last] {
		switch m.Role {
		case models.TypeUserRole:
			fmt.Fprintf(&b, "User: %s\n\n", m.Content)
		case models.TypeAssistantRole:
			if m.Content != "" {
				fmt.Fprintf(&b, "Team: %s\n\n", m.Content)
			}
		}
	}
	return messages[last].Content, strings.TrimSpace(b.String())
}
