package agent

import (
	"context"
	"crypto/rand"
	"time"

	agnoagent "github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/models"
)

// runWithContext runs an agent and cancels the run when ctx ends. The agent
// is built with its own context, so the run is given an ID and cancelled by
// it. The run registers its ID only once it starts, so the cancel is retried
// until the run is found or has finished.
func runWithContext(ctx context.Context, a *agnoagent.Agent, prompt string) (models.RunResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return models.RunResponse{}, context.Cause(ctx)
	}
	id := "run-" + rand.Text()
	finished := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		for !a.CancelRun(id) {
			select {
			case <-finished:
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	})
	resp, err := a.Run(prompt, agnoagent.WithRunID(id))
	close(finished)
	stop()
	if ctx.Err() != nil {
		return resp, context.Cause(ctx)
	}
	return resp, err
}
