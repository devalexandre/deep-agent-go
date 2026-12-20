package agent

import (
	"encoding/json"
	"fmt"

	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

// workspaceShell runs the commands of a shell tool in the workspace. A call
// without working_dir runs in the workspace, not in the directory of the
// process, and a working_dir outside the workspace is refused. Commands can
// still name other paths in their arguments: the data gate and the approval
// settings are what limit those.
type workspaceShell struct {
	toolkit.Tool
	workspace string
}

func inWorkspaceShell(tool toolkit.Tool, workspace string) toolkit.Tool {
	return &workspaceShell{Tool: tool, workspace: workspace}
}

func (s *workspaceShell) Execute(methodName string, input json.RawMessage) (interface{}, error) {
	var args map[string]interface{}
	if err := json.Unmarshal(input, &args); err != nil {
		return nil, fmt.Errorf("read the arguments of %s: %w", methodName, err)
	}
	if args == nil {
		args = map[string]interface{}{}
	}
	dir, _ := args["working_dir"].(string)
	resolved, err := inWorkspace(s.workspace, dir)
	if err != nil {
		return nil, err
	}
	args["working_dir"] = resolved
	data, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	return s.Tool.Execute(methodName, data)
}
