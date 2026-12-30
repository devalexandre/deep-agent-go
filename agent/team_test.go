package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/devalexandre/deep-agent-go/internal/modeltest"
)

func teamMember(t *testing.T, url, workspace, name, role string) *DeepAgent {
	t.Helper()
	member, err := NewDeepAgentWithConfig(DeepAgentConfig{
		ModelID: "openai-like:fake", ModelBaseURL: url, APIKey: "k",
		Workspace: workspace, DisableShell: true, Name: name, Role: role,
	})
	if err != nil {
		t.Fatal(err)
	}
	return member
}

// is reports whether the request is for the member with this role.
func is(r modeltest.Request, role string) bool {
	return strings.Contains(r.System, "Your role: "+role)
}

func isLeader(r modeltest.Request) bool { return strings.Contains(r.System, "You lead") }

func newTeam(t *testing.T, model *modeltest.Server, config TeamConfig, roles ...string) *Team {
	t.Helper()
	workspace := t.TempDir()
	for _, role := range roles {
		config.Members = append(config.Members, teamMember(t, model.URL, workspace, role, role))
	}
	team, err := NewTeam(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = team.Close() })
	return team
}

func TestDispatchRunsTasksAtTheSameTime(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var working atomic.Int32
	both := make(chan struct{})
	model := modeltest.New(t, func(r modeltest.Request) modeltest.Reply {
		if isLeader(r) {
			if !strings.Contains(r.Conversation, "tool:") {
				return modeltest.Reply{Tool: "Team_Dispatch", Args: map[string]any{"tasks": []string{"Coder: read a.go", "reviewer : read b.go"}}}
			}
			return modeltest.Reply{Text: "joined answer"}
		}
		if working.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
		case <-time.After(5 * time.Second):
			t.Error("the tasks did not run at the same time")
		}
		if is(r, "Coder") {
			return modeltest.Reply{Text: "a is fine"}
		}
		return modeltest.Reply{Text: "b is broken"}
	})
	team := newTeam(t, model, TeamConfig{}, "Coder", "Reviewer")

	var events, chunks []string
	answer, err := team.RunWith(context.Background(), TeamRun{
		Task:       "look at both files",
		OnActivity: func(member string, a AgentActivity) { events = append(events, member+" "+a.Type) },
		OnText:     func(chunk string) error { chunks = append(chunks, chunk); return nil },
	})
	if err != nil || answer != "joined answer" {
		t.Fatalf("answer = %q, err = %v", answer, err)
	}
	if strings.Join(chunks, "") != answer || len(chunks) < 2 {
		t.Fatalf("chunks = %q", chunks)
	}
	slices.Sort(events)
	if got := strings.Join(events, ","); got != "Coder member_done,Coder member_start,Reviewer member_done,Reviewer member_start" {
		t.Fatalf("events = %s", got)
	}
	asked := model.Requests()
	last := asked[len(asked)-1].Conversation
	if !strings.Contains(last, "from Coder\na is fine") || !strings.Contains(last, "from Reviewer\nb is broken") {
		t.Fatalf("the leader did not get the results: %s", last)
	}
}

func TestDispatchTellsTheLeaderAboutAWrongTask(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	model := modeltest.New(t, func(r modeltest.Request) modeltest.Reply {
		if !isLeader(r) {
			t.Error("a member worked although one task was wrong")
		}
		if !strings.Contains(r.Conversation, "tool:") {
			return modeltest.Reply{Tool: "Team_Dispatch", Args: map[string]any{"tasks": []string{"Coder: x", "Nobody: y"}}}
		}
		if !strings.Contains(r.Conversation, "the members are: Coder") {
			t.Errorf("the leader was not told the members: %s", r.Conversation)
		}
		return modeltest.Reply{Text: "ok"}
	})
	if _, err := newTeam(t, model, TeamConfig{}, "Coder").Run(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
}

func TestTeamRemembersTheSession(t *testing.T) {
	for _, mode := range []TeamMode{TeamDispatch, TeamChain} {
		t.Run(string(mode), func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			model := modeltest.New(t, func(r modeltest.Request) modeltest.Reply {
				if is(r, "Boss") {
					return modeltest.Reply{Text: "VERDICT: APPROVED"}
				}
				return modeltest.Reply{Text: "created orders.go"}
			})
			ctx := context.Background()
			first := newTeam(t, model, TeamConfig{Mode: mode}, "Coder", "Boss")
			if _, err := first.Run(ctx, "create the orders model"); err != nil {
				t.Fatal(err)
			}
			seen := func(team *Team, run TeamRun) string {
				before := len(model.Requests())
				if _, err := team.RunWith(ctx, run); err != nil {
					t.Fatal(err)
				}
				return model.Requests()[before].Conversation
			}
			remembers := func(text string) bool {
				return strings.Contains(text, "create the orders model") && strings.Contains(text, "created orders.go")
			}

			if got := seen(first, TeamRun{Task: "now test it"}); !remembers(got) {
				t.Fatalf("the follow-up forgot the first run: %s", got)
			}
			// Another team, as after a restart, continues the session.
			again := newTeam(t, model, TeamConfig{Mode: mode, SessionID: first.SessionID()}, "Coder", "Boss")
			if got := seen(again, TeamRun{Task: "and document it"}); !remembers(got) || !strings.Contains(got, "now test it") {
				t.Fatalf("the session was not continued: %s", got)
			}
			if got := seen(first, TeamRun{Task: "hello", SessionID: "other"}); remembers(got) {
				t.Fatalf("another session sees this one: %s", got)
			}
		})
	}
}

func TestChainGoesBackUntilEveryoneApproves(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var mu sync.Mutex
	turns := map[string]int{}
	model := modeltest.New(t, func(r modeltest.Request) modeltest.Reply {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case is(r, "Writer"):
			if !strings.Contains(r.Conversation, "tool:") {
				turns["Writer"]++
				content := []string{"", "v1", "v2", "v3"}[turns["Writer"]]
				return modeltest.Reply{Tool: "Code_WriteFile", Args: map[string]any{"path": "doc.md", "content": content}}
			}
			return modeltest.Reply{Text: "wrote the doc"}
		case is(r, "Reviewer"):
			turns["Reviewer"]++
			if turns["Reviewer"] == 1 {
				return modeltest.Reply{Text: "no title\n\n**VERDICT:** REJECTED"}
			}
			return modeltest.Reply{Text: "good\nVERDICT: APPROVED"}
		default:
			turns["Approver"]++
			if turns["Approver"] == 1 {
				return modeltest.Reply{Text: "too long\nverdict: rejected"}
			}
			return modeltest.Reply{Text: "VERDICT: APPROVED"}
		}
	})
	team := newTeam(t, model, TeamConfig{Mode: TeamChain}, "Writer", "Reviewer", "Approver")

	var flow []string
	answer, err := team.RunWith(context.Background(), TeamRun{Task: "write the doc", OnActivity: func(member string, a AgentActivity) {
		if a.Type == "member_start" || a.Type == "approved" || a.Type == "rejected" {
			flow = append(flow, member+" "+a.Type)
		}
	}})
	if err != nil || answer != "wrote the doc" {
		t.Fatalf("answer = %q, err = %v", answer, err)
	}
	want := []string{
		"Writer member_start", "Reviewer member_start", "Reviewer rejected",
		"Writer member_start", "Reviewer member_start", "Reviewer approved", "Approver member_start", "Approver rejected",
		"Writer member_start", "Reviewer member_start", "Reviewer approved", "Approver member_start", "Approver approved",
	}
	if !slices.Equal(flow, want) {
		t.Fatalf("flow:\n%s", strings.Join(flow, "\n"))
	}
	if data, _ := os.ReadFile(filepath.Join(team.config.Members[0].workspace, "doc.md")); string(data) != "v3" {
		t.Fatalf("doc.md = %q", data)
	}
	var writer []string
	for _, r := range model.Requests() {
		if is(r, "Writer") && !strings.Contains(r.Conversation, "tool:") {
			writer = append(writer, r.Conversation)
		}
	}
	if !strings.Contains(writer[1], "no title") || !strings.Contains(writer[2], "too long") {
		t.Fatalf("the writer did not get the objections: %q", writer)
	}
}

func TestChainNeverReportsRejectedWorkAsApproved(t *testing.T) {
	for name, review := range map[string]string{
		"rejected":   "wrong\nVERDICT: REJECTED",
		"no verdict": "I am not sure about this",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			model := modeltest.New(t, func(r modeltest.Request) modeltest.Reply {
				if is(r, "Writer") {
					return modeltest.Reply{Text: "draft"}
				}
				return modeltest.Reply{Text: review}
			})
			team := newTeam(t, model, TeamConfig{Mode: TeamChain, MaxRounds: 2}, "Writer", "Boss")
			answer, err := team.Run(context.Background(), "write")
			if !errors.Is(err, ErrNotApproved) {
				t.Fatalf("err = %v", err)
			}
			if !strings.HasPrefix(answer, "NOT APPROVED after 2") || !strings.Contains(answer, "draft") {
				t.Fatalf("answer = %q", answer)
			}
			// The team remembers that it was not approved.
			_, _ = team.Run(context.Background(), "again")
			asked := model.Requests()
			if !strings.Contains(asked[len(asked)/2].Conversation, "NOT APPROVED") {
				t.Fatalf("the failure was forgotten: %s", asked[len(asked)/2].Conversation)
			}
		})
	}
}

func TestVerdict(t *testing.T) {
	for text, want := range map[string][2]bool{
		"VERDICT: APPROVED":                                {true, true},
		"## Verdict\n\n**Approved**":                       {true, true},
		"VERDICT: APPROVED\nwait\nVERDICT: REJECTED":       {false, true},
		"VERDICT: APPROVED or VERDICT: REJECTED? REJECTED": {false, true},
		"verdict: not approved":                            {false, false},
		"I approved it":                                    {false, false},
		"":                                                 {false, false},
	} {
		if approved, found := verdict(text); approved != want[0] || found != want[1] {
			t.Errorf("verdict(%q) = %v, %v", text, approved, found)
		}
	}
}

func TestTeamLearnsWithTheBrain(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	model := modeltest.New(t, func(r modeltest.Request) modeltest.Reply {
		switch {
		case is(r, "Boss"):
			return modeltest.Reply{Text: "VERDICT: APPROVED"}
		case is(r, "Writer"):
			return modeltest.Reply{Text: "used make zebra"}
		case strings.Contains(r.Conversation, "tool:"):
			return modeltest.Reply{Text: "saved"}
		default: // the curator
			return modeltest.Reply{Tool: "Brain_Remember", Args: map[string]any{"topic": "Build", "subtopic": "Command", "content": "the build command is make zebra"}}
		}
	})
	workspace := t.TempDir()
	var members []*DeepAgent
	for _, name := range []string{"Writer", "Boss"} {
		m, err := NewDeepAgentWithConfig(DeepAgentConfig{
			ModelID: "openai-like:fake", ModelBaseURL: model.URL, APIKey: "k",
			Workspace: workspace, DisableShell: true, Name: name, Role: name, Brain: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		members = append(members, m)
	}
	team, err := NewTeam(TeamConfig{Mode: TeamChain, Members: members})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := team.Run(ctx, "find the build command"); err != nil {
		t.Fatal(err)
	}
	before := len(model.Requests())
	// A new session knows it from the brain, not from the history.
	if _, err := team.RunWith(ctx, TeamRun{Task: "run the build command", SessionID: "new"}); err != nil {
		t.Fatal(err)
	}
	if got := model.Requests()[before].Conversation; !strings.Contains(got, "the build command is make zebra") {
		t.Fatalf("the team did not learn: %s", got)
	}
}

func TestTeamStopsWithTheContext(t *testing.T) {
	for _, mode := range []TeamMode{TeamDispatch, TeamChain} {
		t.Run(string(mode), func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			stopped := make(chan struct{})
			model := modeltest.New(t, func(r modeltest.Request) modeltest.Reply {
				if isLeader(r) {
					return modeltest.Reply{Tool: "Team_Dispatch", Args: map[string]any{"tasks": []string{"Coder: work"}}}
				}
				cancel()
				select {
				case <-r.HTTP.Context().Done():
					close(stopped)
				case <-time.After(5 * time.Second):
				}
				return modeltest.Reply{Text: "late"}
			})
			team := newTeam(t, model, TeamConfig{Mode: mode}, "Coder", "Boss")
			if _, err := team.Run(ctx, "work"); !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v", err)
			}
			select {
			case <-stopped:
			case <-time.After(5 * time.Second):
				t.Fatal("the member kept working after the run was cancelled")
			}
		})
	}
}

func TestTeamConfigErrors(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	workspace := t.TempDir()
	member := func(name, role string) *DeepAgent {
		return teamMember(t, "http://127.0.0.1:1", workspace, name, role)
	}
	phased, err := NewDeepAgentWithConfig(DeepAgentConfig{
		ModelID: "openai-like:fake", ModelBaseURL: "http://127.0.0.1:1", APIKey: "k",
		Workspace: workspace, Name: "P", Role: "r", DeepStrategy: DeepStrategyPhased,
	})
	if err != nil {
		t.Fatal(err)
	}
	for want, config := range map[string]TeamConfig{
		"no members":     {},
		"named \"a\"":    {Members: []*DeepAgent{member("A", "x"), member("a", "y")}},
		"has no Role":    {Members: []*DeepAgent{member("A", "")}},
		"unknown mode":   {Mode: "vote", Members: []*DeepAgent{member("A", "x")}},
		"a chain needs":  {Mode: TeamChain, Members: []*DeepAgent{member("A", "x")}},
		"is nil":         {Members: []*DeepAgent{nil}},
		"phased":         {Members: []*DeepAgent{phased}},
		"leader model: ": {ModelID: "nope:x", Members: []*DeepAgent{member("A", "x")}},
	} {
		if _, err := NewTeam(config); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want an error with %q, got %v", want, err)
		}
	}
	if _, err := phased.AgnoAgent(); err == nil {
		t.Error("a phased agent was returned as one Agno Go agent")
	}
}
