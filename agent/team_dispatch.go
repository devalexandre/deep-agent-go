package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

// dispatch prepares the model call of the leader: its instructions, the
// conversation, and the tool that sends tasks to the members of this run.
func (r *teamRun) dispatch(ctx context.Context, messages []models.Message, options []models.Option) ([]models.Message, []models.Option) {
	out := []models.Message{{Role: models.TypeSystemRole, Content: r.team.leaderInstructions()}}
	for _, m := range messages {
		if m.Role != models.TypeSystemRole {
			out = append(out, m)
		}
	}
	tool := newDispatchTool(ctx, r)
	return out, append(append([]models.Option(nil), options...), models.WithTools([]toolkit.Tool{tool}))
}

func (t *Team) leaderInstructions() string {
	var b strings.Builder
	fmt.Fprintf(&b, "You lead %q, a team of software engineering agents. You talk to the user; the members do the work.\n", t.config.Name)
	if t.config.Description != "" {
		fmt.Fprintf(&b, "%s\n", t.config.Description)
	}
	b.WriteString("\nMembers\n")
	for _, m := range t.config.Members {
		fmt.Fprintf(&b, "- %s: %s Workspace: %s\n", m.chatName, m.config.Role, m.workspace)
	}
	b.WriteString(`
How to work
- Send work with Team_Dispatch. You have no other tool: you cannot read files or run commands yourself.
- The tasks of one call run at the same time. Put together only tasks that do not depend on each other and do not change the same files. Wait for the results before you send work that needs them.
- The same member can get several tasks in one call.
- A member sees only the text of its task, not this conversation or the other members' results. Write each task complete: the goal, the paths, what you already know, what to return.
- Read the results. If something is missing, wrong or in conflict, send another task. Have changes checked by a member whose role fits, when there is one.
- Answer directly, without sending work, when the conversation already has the answer.
- Never say that something was done, checked or found unless a member reported it. Say what failed.
- Reply in the language of the user. Lead with the outcome.
`)
	if len(t.config.Instructions) > 0 {
		fmt.Fprintf(&b, "\nInstructions\n%s\n", strings.Join(t.config.Instructions, "\n"))
	}
	return b.String()
}

// dispatchTool sends tasks to the members. It belongs to one model call, as
// Agno Go gives tools no context: without it, a cancelled run would leave the
// members working.
type dispatchTool struct {
	toolkit.Toolkit
	ctx context.Context
	run *teamRun
}

// TeamDispatchParams are the arguments of Team_Dispatch.
type TeamDispatchParams struct {
	Tasks []string `json:"tasks" description:"The tasks to run at the same time. Start each with the name of the member and a colon: \"Coder: add a health endpoint in api/server.go ...\"." required:"true"`
}

func newDispatchTool(ctx context.Context, run *teamRun) *dispatchTool {
	t := &dispatchTool{ctx: ctx, run: run}
	t.Toolkit = toolkit.NewToolkit()
	t.Toolkit.Name = "Team"
	t.Toolkit.Description = "Send work to the members of the team."
	t.Toolkit.Register("Dispatch", "Sends tasks to members, runs them at the same time and returns every result.", t, t.Dispatch, TeamDispatchParams{})
	return t
}

type memberTask struct {
	member *DeepAgent
	task   string
}

// Dispatch runs the tasks. The failure of a member is a result the leader
// reads; only the end of the run is an error.
func (t *dispatchTool) Dispatch(params TeamDispatchParams) (interface{}, error) {
	if len(params.Tasks) == 0 {
		return nil, errors.New("tasks is empty")
	}
	tasks := make([]memberTask, len(params.Tasks))
	for i, raw := range params.Tasks {
		task, err := t.run.team.parseTask(raw)
		if err != nil {
			return nil, fmt.Errorf("no task was started: task %d: %w", i+1, err)
		}
		tasks[i] = task
	}

	results := make([]string, len(tasks))
	slots := make(chan struct{}, t.run.team.config.MaxConcurrency)
	var wg sync.WaitGroup
	for i, task := range tasks {
		wg.Go(func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-t.ctx.Done():
				return
			}
			answer, err := t.run.runMember(t.ctx, task.member, task.task, task.task)
			if err != nil {
				results[i] = "FAILED: " + err.Error()
				return
			}
			results[i] = answer
			t.run.learn(t.ctx, task.member, fmt.Sprintf("Task:\n%s\n\nWhat the agent reported:\n%s", task.task, answer))
		})
	}
	wg.Wait()
	if t.ctx.Err() != nil {
		return nil, context.Cause(t.ctx)
	}

	var b strings.Builder
	for i, task := range tasks {
		fmt.Fprintf(&b, "## Result %d, from %s\n%s\n\n", i+1, task.member.chatName, results[i])
	}
	return strings.TrimSpace(b.String()), nil
}

// parseTask reads "Member: task".
func (t *Team) parseTask(raw string) (memberTask, error) {
	raw = strings.TrimSpace(raw)
	var names []string
	for _, m := range t.config.Members {
		names = append(names, m.chatName)
		if len(raw) <= len(m.chatName) || !strings.EqualFold(raw[:len(m.chatName)], m.chatName) {
			continue
		}
		text, ok := strings.CutPrefix(strings.TrimSpace(raw[len(m.chatName):]), ":")
		if !ok {
			continue
		}
		if text = strings.TrimSpace(text); text == "" {
			return memberTask{}, fmt.Errorf("the task for %s is empty", m.chatName)
		}
		return memberTask{member: m, task: text}, nil
	}
	return memberTask{}, fmt.Errorf("start it with a member and a colon; the members are: %s", strings.Join(names, ", "))
}
