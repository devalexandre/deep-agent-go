package agent

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/devalexandre/agno-golang/agno/models"
)

// chain passes the task through the members until all approve the work, or
// the rounds are over. The loop is code, not a decision of a model: work that
// was rejected is never reported as approved.
func (r *teamRun) chain(ctx context.Context, messages []models.Message) (string, error) {
	task, earlier := conversation(messages)
	if task == "" {
		return "", errors.New("team task cannot be empty")
	}
	var request strings.Builder
	if earlier != "" {
		fmt.Fprintf(&request, "EARLIER IN THIS CONVERSATION\n%s\n\n", earlier)
	}
	if len(r.team.config.Instructions) > 0 {
		fmt.Fprintf(&request, "TEAM INSTRUCTIONS\n%s\n\n", strings.Join(r.team.config.Instructions, "\n"))
	}
	fmt.Fprintf(&request, "REQUEST OF THE USER\n%s", task)

	worker, checkers := r.team.config.Members[0], r.team.config.Members[1:]
	var work, objection string
	var objections []string
	for round := 1; round <= r.team.config.MaxRounds; round++ {
		prompt := request.String()
		if objection != "" {
			prompt += fmt.Sprintf("\n\nYOUR PREVIOUS WORK ON IT\n%s\n\nIT WAS REJECTED\n%s\n\nFix what was rejected; your earlier changes are still in the workspace. Report the complete result, not only what changed since.", work, objection)
		}
		var err error
		if work, err = r.runMember(ctx, worker, task, prompt); err != nil {
			return "", fmt.Errorf("%s: %w", worker.chatName, err)
		}

		if objection, err = r.check(ctx, checkers, task, request.String(), worker.chatName, work, objection); err != nil {
			return "", err
		}
		if objection == "" {
			report := fmt.Sprintf("Task:\n%s\n\nApproved result:\n%s", task, work)
			if len(objections) > 0 {
				report += "\n\nWhat was rejected on the way, and fixed:\n" + strings.Join(objections, "\n\n")
			}
			r.learn(ctx, worker, report)
			return work, nil
		}
		objections = append(objections, objection)
	}
	r.outcome = fmt.Errorf("%w after %d round(s)", ErrNotApproved, r.team.config.MaxRounds)
	return fmt.Sprintf("NOT APPROVED after %d round(s).\n\n%s\n\nWork so far:\n%s", r.team.config.MaxRounds, objection, work), nil
}

// check has each member check the work, in order. It returns the first
// rejection, or nothing when all approve.
func (r *teamRun) check(ctx context.Context, checkers []*DeepAgent, task, request, worker, work, previous string) (string, error) {
	var approvals strings.Builder
	for _, checker := range checkers {
		prompt := fmt.Sprintf("%s\n\nWORK REPORTED BY %s\n%s", request, worker, work)
		if previous != "" {
			prompt += "\n\nWHY THE PREVIOUS VERSION WAS REJECTED\n" + previous
		}
		if approvals.Len() > 0 {
			prompt += "\n\nAPPROVED SO FAR BY\n" + approvals.String()
		}
		prompt += `

YOUR PART
Decide, from your role, whether this work fulfills the request. Check the work itself, in the files when it changed files, not only the report. Do not fix it: say what is wrong and where. Reject only for problems that must be fixed, and approve when there are none.
End your answer with one line:
VERDICT: APPROVED
or
VERDICT: REJECTED`

		review, err := r.runMember(ctx, checker, task, prompt)
		if err != nil {
			return "", fmt.Errorf("%s: %w", checker.chatName, err)
		}
		approved, found := verdict(review)
		if !found {
			if approved, err = askVerdict(ctx, checker, review); err != nil {
				return "", fmt.Errorf("%s: %w", checker.chatName, err)
			}
		}
		if !approved {
			r.emit(checker, AgentActivity{Type: "rejected", Summary: "Rejected the work", Result: review})
			return fmt.Sprintf("Rejected by %s:\n%s", checker.chatName, review), nil
		}
		r.emit(checker, AgentActivity{Type: "approved", Summary: "Approved the work", Result: review})
		fmt.Fprintf(&approvals, "%s:\n%s\n\n", checker.chatName, review)
	}
	return "", nil
}

var verdictPattern = regexp.MustCompile(`(?i)\bverdict\W*(approved|rejected)\b`)

// verdict reads the last verdict of a review.
func verdict(review string) (approved, found bool) {
	matches := verdictPattern.FindAllStringSubmatch(review, -1)
	if len(matches) == 0 {
		return false, false
	}
	return strings.EqualFold(matches[len(matches)-1][1], "approved"), true
}

// askVerdict asks once more for the verdict of a review without one. Without a
// clear answer the work is not approved.
func askVerdict(ctx context.Context, checker *DeepAgent, review string) (bool, error) {
	resp, err := checker.model.Invoke(ctx, []models.Message{
		{Role: models.TypeSystemRole, Content: "You read a review and give its verdict. Reply with one line only, VERDICT: APPROVED or VERDICT: REJECTED. When the review asks for a fix or is not clear, it is REJECTED."},
		{Role: models.TypeUserRole, Content: "REVIEW\n" + review},
	})
	if err != nil {
		if ctx.Err() != nil {
			return false, context.Cause(ctx)
		}
		return false, err
	}
	approved, _ := verdict(resp.Content)
	return approved, nil
}
