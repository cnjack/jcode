package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"
)

// Eino expects a synchronous CallToolResult. Keep the SDK's request metadata,
// headers and IDs, resolving task envelopes before its normal result decoder.
type mcpTaskClient struct {
	*client.Client
	entry    *mcpEntry
	required map[string]bool // populated once during discovery
}

type mcpTaskTransport struct {
	transport.Interface
	cli *mcpTaskClient
}

type mcpTaskHTTP struct {
	*mcpTaskTransport
	http transport.HTTPConnection
}

func (t *mcpTaskHTTP) SetProtocolVersion(version string) { t.http.SetProtocolVersion(version) }
func (t *mcpTaskTransport) SetRequestHandler(h transport.RequestHandler) {
	if bi, ok := t.Interface.(transport.BidirectionalInterface); ok {
		bi.SetRequestHandler(h)
	}
}

func newMCPTaskClient(base transport.Interface, e *mcpEntry) *mcpTaskClient {
	cli := &mcpTaskClient{entry: e, required: make(map[string]bool)}
	tr := &mcpTaskTransport{Interface: base, cli: cli}
	var wrapped transport.Interface = tr
	if http, ok := base.(transport.HTTPConnection); ok {
		wrapped = &mcpTaskHTTP{tr, http}
	}
	cli.Client = client.NewClient(wrapped)
	return cli
}

func (c *mcpTaskClient) ListTools(ctx context.Context, req mcp.ListToolsRequest) (*mcp.ListToolsResult, error) {
	result, err := c.Client.ListTools(ctx, req)
	if err == nil {
		for _, t := range result.Tools {
			if t.Execution != nil && t.Execution.TaskSupport == mcp.TaskSupportRequired {
				c.required[t.Name] = true
			}
		}
	}
	return result, err
}

func (c *mcpTaskClient) CallTool(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if !c.entry.acquire() {
		return nil, errors.New("MCP connection changed or unavailable; refresh the tool catalog")
	}
	defer c.entry.release()
	if c.required[req.Params.Name] {
		req.Params.Task = &mcp.TaskParams{}
	}
	return c.Client.CallTool(ctx, req)
}

func (t *mcpTaskTransport) SendRequest(ctx context.Context, req transport.JSONRPCRequest) (*transport.JSONRPCResponse, error) {
	res, err := t.Interface.SendRequest(ctx, req)
	if err != nil {
		// JSON-RPC method errors are valid responses. Only a failed transport
		// invalidates the connection, and a cancelled caller never invalidates peers.
		if ctx.Err() == nil {
			t.cli.entry.transportFailure(err)
		}
		return nil, err
	}
	if req.Method != string(mcp.MethodToolsCall) || res.Error != nil {
		return res, nil
	}
	var created mcp.CreateTaskResult
	if err := json.Unmarshal(res.Result, &created); err != nil {
		return nil, err
	}
	id := created.Task.TaskId
	if id == "" {
		return res, nil
	}
	// This receiver is bound to the original connection for the whole lease.
	status, err := t.cli.WaitForTask(ctx, mcp.GetTaskRequest{Params: mcp.GetTaskParams{TaskId: id}}, time.Second)
	if err != nil && ctx.Err() != nil {
		// Hold the original lease through best-effort remote cancellation.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_, _ = t.cli.CancelTask(cleanup, mcp.CancelTaskRequest{Params: mcp.CancelTaskParams{TaskId: id}})
	}
	if err != nil {
		return nil, err
	}
	if status.TaskId != id {
		return nil, errors.New("MCP task ID changed while polling")
	}
	if status.Status != mcp.TaskStatusCompleted {
		return nil, fmt.Errorf("MCP task finished with status %s", status.Status)
	}
	result, err := t.cli.TaskResult(ctx, mcp.TaskResultRequest{Params: mcp.TaskResultParams{TaskId: id}})
	if err != nil {
		return nil, err
	}
	res.Result, err = json.Marshal(result)
	return res, err
}
