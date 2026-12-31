package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"

	"github.com/cnjack/jcode/internal/toolpolicy"
)

const MaxWriteFileSize = 10 * 1024 * 1024 // 10MB

type WriteInput struct {
	FilePath string `json:"file_path"`
	Content  string `json:"content"`
}

func (e *Env) NewWriteTool() tool.InvokableTool {
	info := &schema.ToolInfo{
		Name: "write",
		Desc: "Write content to a file, creating it if it doesn't exist or overwriting if it does. Works on both local and remote (SSH) machines.",
		ParamsOneOf: schema.NewParamsOneOfByParams(map[string]*schema.ParameterInfo{
			"file_path": {
				Type:     schema.String,
				Desc:     "The absolute path to the file to write (preferred). Relative paths are resolved against the working directory.",
				Required: true,
			},
			"content": {
				Type:     schema.String,
				Desc:     "The full content to write to the file.",
				Required: true,
			},
		}),
	}

	return &writeTool{env: e, info: info}
}

type writeTool struct {
	env  *Env
	info *schema.ToolInfo
}

func (w *writeTool) Info(_ context.Context) (*schema.ToolInfo, error) {
	return w.info, nil
}

func (w *writeTool) InvokableRun(ctx context.Context, argumentsInJSON string, opts ...tool.Option) (string, error) {
	var input WriteInput
	if err := json.Unmarshal([]byte(argumentsInJSON), &input); err != nil {
		return "", toolErrf("invalid_args", hintInvalidJSON, "failed to parse input: %w", err)
	}

	if input.FilePath == "" {
		return "", toolErrf("missing_param", missingParamHint("file_path"), "file_path is required")
	}
	input.FilePath = w.env.ResolvePath(input.FilePath)

	// File size limit.
	if len(input.Content) > MaxWriteFileSize {
		return "", fmt.Errorf("content too large (%d bytes, max %d)", len(input.Content), MaxWriteFileSize)
	}

	m, err := w.env.beginMutation(ctx, input.FilePath)
	if err != nil {
		return "", err
	}
	defer m.release()
	if toolpolicy.WrittenInBatch(ctx, m.key.scope, m.key.path) {
		return fmt.Sprintf("conflict: file %s was already changed in this batch. Re-read it before replacing its contents", input.FilePath), nil
	}
	fi, err := m.exec.Stat(ctx, input.FilePath)
	if err != nil {
		return "", fmt.Errorf("failed to inspect file %s before writing: %w", input.FilePath, err)
	}
	isNew := fi == nil || !fi.Exists

	var existing []byte
	if !isNew {
		existing, err = m.exec.ReadFile(ctx, input.FilePath)
		if err != nil {
			return "", fmt.Errorf("failed to read existing file %s before writing: %w", input.FilePath, err)
		}
		if err := m.checkConflict(existing); err != nil {
			return err.Error(), nil
		}
	}
	backupPath, err := m.commit(ctx, existing, []byte(input.Content), isNew)
	if err != nil {
		return "", err
	}
	oldContent := string(existing)
	lines := strings.Count(input.Content, "\n") + 1
	action := "Created"
	if !isNew {
		action = "Wrote"
	}

	var result strings.Builder
	fmt.Fprintf(&result, "%s %s (%d lines, %d bytes)", action, input.FilePath, lines, len(input.Content))
	if backupPath != "" {
		fmt.Fprintf(&result, "\nBackup: %s", backupPath)
	}

	// Unified diff for overwrites.
	if !isNew && oldContent != "" && oldContent != input.Content {
		diff := generateUnifiedDiff(oldContent, input.Content, filepath.Base(input.FilePath))
		if diff != "" {
			result.WriteString("\n\n```diff\n")
			result.WriteString(diff)
			result.WriteString("```")
		}
	}

	return result.String(), nil
}
