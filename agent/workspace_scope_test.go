package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agnoagent "github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

func TestCodeToolsStayInTheWorkspace(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o644)
	os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n"), 0o644)
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	code := NewCodeTool(root)

	for _, path := range []string{
		filepath.Join(outside, "secret.txt"),
		"../" + filepath.Base(outside) + "/secret.txt",
		"escape/secret.txt",
		"/etc/hostname",
	} {
		_, err := code.ReadFile(CodeReadParams{Path: path})
		var outsideErr *OutsideWorkspaceError
		if !errors.As(err, &outsideErr) {
			t.Errorf("ReadFile(%q): err = %v, want an outside-workspace error", path, err)
		}
	}
	if _, err := code.WriteFile(CodeWriteParams{Path: "escape/new.txt", Content: "x"}); err == nil {
		t.Error("WriteFile through a symlink to outside the workspace was allowed")
	}
	if _, err := os.Stat(filepath.Join(outside, "new.txt")); err == nil {
		t.Error("a file was written outside the workspace")
	}

	if _, err := code.ReadFile(CodeReadParams{Path: "main.go"}); err != nil {
		t.Errorf("relative path inside: %v", err)
	}
	if _, err := code.ReadFile(CodeReadParams{Path: filepath.Join(root, "main.go")}); err != nil {
		t.Errorf("absolute path inside: %v", err)
	}
	if _, err := code.WriteFile(CodeWriteParams{Path: "pkg/new/file.go", Content: "package new\n"}); err != nil {
		t.Errorf("new file inside: %v", err)
	}
}

// recordTool records the arguments of its calls.
type recordTool struct {
	*toolkit.Toolkit
	got map[string]interface{}
}

func (r *recordTool) Execute(_ string, input json.RawMessage) (interface{}, error) {
	return "ok", json.Unmarshal(input, &r.got)
}

func TestShellRunsInTheWorkspace(t *testing.T) {
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, "sub"), 0o755)
	tk := toolkit.NewToolkit()
	rec := &recordTool{Toolkit: &tk}
	shell := inWorkspaceShell(rec, root)

	if _, err := shell.Execute("ShellTool_Execute", json.RawMessage(`{"command":"ls"}`)); err != nil {
		t.Fatal(err)
	}
	if want, _ := filepath.Abs(root); rec.got["working_dir"] != want {
		t.Errorf("without working_dir the command ran in %v, want the workspace %s", rec.got["working_dir"], want)
	}
	if _, err := shell.Execute("ShellTool_Execute", json.RawMessage(`{"command":"ls","working_dir":"sub"}`)); err != nil {
		t.Fatal(err)
	}
	if got, _ := rec.got["working_dir"].(string); !strings.HasSuffix(got, string(filepath.Separator)+"sub") {
		t.Errorf("working_dir sub became %q", got)
	}
	rec.got = nil
	if _, err := shell.Execute("ShellTool_Execute", json.RawMessage(`{"command":"ls","working_dir":"/"}`)); err == nil || rec.got != nil {
		t.Errorf("a working_dir outside the workspace ran: err=%v args=%v", err, rec.got)
	}
}

// blockingModel answers only when its context ends.
type blockingModel struct{ started chan struct{} }

func (m *blockingModel) Invoke(ctx context.Context, _ []models.Message, _ ...models.Option) (*models.MessageResponse, error) {
	close(m.started)
	<-ctx.Done()
	return nil, ctx.Err()
}
func (m *blockingModel) AInvoke(context.Context, []models.Message, ...models.Option) (<-chan *models.MessageResponse, <-chan error) {
	return nil, nil
}
func (m *blockingModel) InvokeStream(ctx context.Context, msgs []models.Message, opts ...models.Option) error {
	_, err := m.Invoke(ctx, msgs, opts...)
	return err
}
func (m *blockingModel) AInvokeStream(context.Context, []models.Message, ...models.Option) (<-chan *models.MessageResponse, <-chan error) {
	return nil, nil
}
func (m *blockingModel) GetID() string { return "blocking" }

func TestCancellingTheContextStopsTheRun(t *testing.T) {
	model := &blockingModel{started: make(chan struct{})}
	a, err := agnoagent.NewAgent(agnoagent.AgentConfig{Context: context.Background(), Model: model})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := runWithContext(ctx, a, "hello")
		done <- err
	}()
	<-model.started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the run kept going after its context was cancelled")
	}
}

func TestACancelledContextDoesNotStartTheRun(t *testing.T) {
	model := &blockingModel{started: make(chan struct{})}
	a, _ := agnoagent.NewAgent(agnoagent.AgentConfig{Context: context.Background(), Model: model})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := runWithContext(ctx, a, "hello"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	select {
	case <-model.started:
		t.Fatal("the model was called")
	default:
	}
}
