package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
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

// teamModel plays the leader, a Coder that writes a file and a Reviewer.
func teamModel(r modeltest.Request) modeltest.Reply {
	switch {
	case strings.Contains(r.System, "Your role: writes code"):
		if !strings.Contains(r.Conversation, "tool:") {
			return modeltest.Reply{Tool: "Code_WriteFile", Args: map[string]any{"path": "hello.txt", "content": "hi"}}
		}
		return modeltest.Reply{Text: "wrote hello.txt"}
	case strings.Contains(r.System, "Your role: reviews code"):
		return modeltest.Reply{Text: "review: looks fine"}
	case strings.Contains(r.System, "coordination plan"):
		return modeltest.Reply{Text: `{"tasks":[{"member":"Coder","task":"write it","stage":1},{"member":"Reviewer","task":"review it","stage":2}]}`}
	case strings.Contains(r.System, "synthesiz"):
		return modeltest.Reply{Text: "team answer"}
	default: // routing, and the conflict check of collaborate
		return modeltest.Reply{Text: "Reviewer"}
	}
}

func newTestTeam(t *testing.T, model *modeltest.Server, mode TeamMode, parallel bool) (*Team, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	workspace := t.TempDir()
	team, err := NewTeam(TeamConfig{
		Name: "Squad", Mode: mode, Parallel: parallel,
		Members: []*DeepAgent{
			teamMember(t, model.URL, workspace, "Coder", "writes code"),
			teamMember(t, model.URL, workspace, "Reviewer", "reviews code"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = team.Close() })
	return team, workspace
}

func TestTeamCoordinates(t *testing.T) {
	model := modeltest.New(t, teamModel)
	team, workspace := newTestTeam(t, model, "", false)

	var wrote []string
	answer, err := team.RunWithActivity(context.Background(), "say hi in a file", func(member string, a AgentActivity) {
		if a.Type == "tool_done" {
			wrote = append(wrote, member+" "+a.Path)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if answer != "team answer" {
		t.Fatalf("answer = %q", answer)
	}
	file := filepath.Join(workspace, "hello.txt")
	if data, err := os.ReadFile(file); err != nil || string(data) != "hi" {
		t.Fatalf("the Coder did not write the file: %q %v", data, err)
	}
	if len(wrote) != 1 || wrote[0] != "Coder "+file {
		t.Fatalf("activity = %v", wrote)
	}
	for _, r := range model.Requests() {
		if strings.Contains(r.System, "Your role: reviews code") && !strings.Contains(r.Conversation, "wrote hello.txt") {
			t.Fatalf("the Reviewer did not get the Coder's result: %s", r.Conversation)
		}
	}
}

func TestTeamRoutesToOneMember(t *testing.T) {
	team, workspace := newTestTeam(t, modeltest.New(t, teamModel), TeamRoute, false)
	answer, err := team.Run(context.Background(), "review the code")
	if err != nil || answer != "review: looks fine" {
		t.Fatalf("answer = %q, err = %v", answer, err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "hello.txt")); err == nil {
		t.Fatal("the Coder worked on a task routed to the Reviewer")
	}
}

func TestTeamCollaboratesInParallelAndStreams(t *testing.T) {
	model := modeltest.New(t, teamModel)
	team, _ := newTestTeam(t, model, TeamCollaborate, true)
	var chunks []string
	answer, err := team.RunStream(context.Background(), "look at it", func(chunk string) error {
		chunks = append(chunks, chunk)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if answer != "team answer" || strings.Join(chunks, "") != answer || len(chunks) < 2 {
		t.Fatalf("answer = %q, chunks = %q", answer, chunks)
	}
	var coder, reviewer bool
	for _, r := range model.Requests() {
		coder = coder || strings.Contains(r.System, "Your role: writes code")
		reviewer = reviewer || strings.Contains(r.System, "Your role: reviews code")
	}
	if !coder || !reviewer {
		t.Fatalf("coder ran: %v, reviewer ran: %v", coder, reviewer)
	}
}

func TestTeamStopsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	model := modeltest.New(t, func(r modeltest.Request) modeltest.Reply {
		if strings.Contains(r.System, "Your role:") {
			cancel()
			select {
			case <-r.HTTP.Context().Done():
			case <-time.After(5 * time.Second):
				t.Error("the member's model call was not cancelled")
			}
		}
		return teamModel(r)
	})
	team, _ := newTestTeam(t, model, TeamCollaborate, false)
	if _, err := team.Run(ctx, "work"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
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
