package agent

import (
	"fmt"
	"strings"

	agnoagent "github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/storage"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

// servedHistoryRuns is how many earlier runs of a session a served agent sees.
const servedHistoryRuns = 4

// buildLeadAgent builds the agent that takes a task from start to finish.
// With a database it remembers the earlier runs of the session it is run with.
func (c *DeepAgent) buildLeadAgent(db storage.DB) (*agnoagent.Agent, error) {
	tools := append(append([]toolkit.Tool(nil), c.toolset...), c.plan)
	instructions := pickBuilder(c.config.Prompts.Deep, deepAgentInstructions)(c.workspace, c.knowledge)
	if role := strings.TrimSpace(c.config.Role); role != "" {
		instructions = fmt.Sprintf("Your role: %s\nStay within this role, also where the instructions below say more in general.\n\n%s", role, instructions)
	}
	return c.newRoleAgentWithSession(
		c.model, tools, c.skillsLoader,
		c.chatName, "Coding agent that takes a task from start to finish",
		instructions, c.leadSkills, deepToolCallLimit(c.config.ToolCallLimit),
		db, "", db != nil, servedHistoryRuns,
	)
}

// AgnoAgent returns the deep agent as an Agno Go agent, to serve it with
// AgentOS or to use it in your own Agno Go code. It has the same model, tools,
// guard and instructions as a deep run, and remembers the earlier runs of the
// session given with agnoagent.WithSessionID.
//
// It is the single agent loop: the recall before a run and the brain update
// after it belong to DeepWork, though the Brain tool is there. The phased
// strategy is not one agent, so it returns an error.
func (c *DeepAgent) AgnoAgent() (*agnoagent.Agent, error) {
	if err := c.requireSingleAgent(); err != nil {
		return nil, err
	}
	return c.buildLeadAgent(c.sessionDB)
}

// requireSingleAgent rejects the phased strategy where one agent is needed.
func (c *DeepAgent) requireSingleAgent() error {
	if deepStrategy(c.config.DeepStrategy) == DeepStrategyPhased {
		return fmt.Errorf("agent %q uses the %q strategy; teams and AgentOS need %q", c.chatName, DeepStrategyPhased, DeepStrategyAgent)
	}
	return nil
}
