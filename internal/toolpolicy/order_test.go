package toolpolicy

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
)

type batchRead struct{}

func (batchRead) Info(context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{Name: "lookup"}, nil
}
func (batchRead) ParallelRead(arg string) bool { return arg == "read" }

func testBatch(ctx context.Context, t *testing.T, m adk.ChatModelAgentMiddleware, actions ...string) context.Context {
	t.Helper()
	ctx, _, err := m.BeforeAgent(ctx, &adk.ChatModelAgentContext{Tools: []tool.BaseTool{batchRead{}}})
	if err != nil {
		t.Fatal(err)
	}
	var calls []schema.ToolCall
	for i, a := range actions {
		name := "lookup"
		if a == "unknown" {
			name = "read" // A familiar name is not sufficient to run in parallel.
		}
		calls = append(calls, schema.ToolCall{ID: fmt.Sprint(i), Function: schema.FunctionCall{Name: name, Arguments: a}})
	}
	ctx, _, err = m.AfterModelRewriteState(ctx, &adk.ChatModelAgentState{Messages: []*schema.Message{schema.AssistantMessage("", calls)}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}

func TestBatchOrderIndependentReadsAndUnknownCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewBatchOrder()
		ctx := testBatch(t.Context(), t, m, "read", "read", "unknown", "read", "write")
		var started [5]bool
		var gate [5]chan struct{}
		for i := range gate {
			gate[i] = make(chan struct{})
			call, err := m.WrapInvokableToolCall(ctx, func(context.Context, string, ...tool.Option) (string, error) {
				started[i] = true
				<-gate[i]
				return "ok", nil
			}, &adk.ToolContext{CallID: fmt.Sprint(i)})
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				if _, err := call(ctx, ""); err != nil {
					t.Error(err)
				}
			}()
		}
		want := func(count int) {
			t.Helper()
			synctest.Wait()
			for i, active := range started {
				if active != (i < count) {
					t.Fatalf("expected first %d calls to have started, got %v", count, started)
				}
			}
		}
		want(2)
		close(gate[1])
		want(2)
		close(gate[0])
		want(3)
		close(gate[2])
		want(4)
		close(gate[3])
		want(5)
		close(gate[4])
	})
}

func TestBatchOrderCancelFailureAndNestedRun(t *testing.T) {
	m := NewBatchOrder()
	parent := testBatch(t.Context(), t, m, "write", "write", "write")
	child := testBatch(parent, t, m, "write", "write")
	stop := errors.New("stop")
	invoke := func(ctx context.Context, id string, result error) error {
		t.Helper()
		call, err := m.WrapEnhancedInvokableToolCall(ctx, func(context.Context, *schema.ToolArgument, ...tool.Option) (*schema.ToolResult, error) {
			return &schema.ToolResult{}, result
		}, &adk.ToolContext{CallID: id})
		if err != nil {
			t.Fatal(err)
		}
		_, err = call(ctx, &schema.ToolArgument{})
		return err
	}
	if !errors.Is(invoke(child, "0", stop), stop) || invoke(child, "1", nil) == nil {
		t.Fatal("fatal endpoint error did not stop its successor")
	}
	if err := invoke(parent, "0", nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(parent)
	cancel()
	if !errors.Is(invoke(ctx, "1", nil), context.Canceled) || invoke(parent, "2", nil) == nil {
		t.Fatal("cancellation did not release and stop remaining calls")
	}
	for _, ids := range [][]string{{"x", "x"}, {"x", ""}} {
		state := &adk.ChatModelAgentState{Messages: []*schema.Message{schema.AssistantMessage("", []schema.ToolCall{{ID: ids[0]}, {ID: ids[1]}})}}
		if _, _, err := m.AfterModelRewriteState(parent, state, nil); err == nil {
			t.Errorf("accepted ambiguous call IDs %v", ids)
		}
	}
}

func TestBatchOrderWaitsForNativeStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewBatchOrder()
		ctx := testBatch(t.Context(), t, m, "write", "read")
		reader, writer := schema.Pipe[string](0)
		first, err := m.WrapStreamableToolCall(ctx, func(context.Context, string, ...tool.Option) (*schema.StreamReader[string], error) {
			return reader, nil
		}, &adk.ToolContext{CallID: "0"})
		if err != nil {
			t.Fatal(err)
		}
		var ran bool
		second, err := m.WrapInvokableToolCall(ctx, func(context.Context, string, ...tool.Option) (string, error) {
			ran = true
			return "", nil
		}, &adk.ToolContext{CallID: "1"})
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			result, err := first(ctx, "")
			if err != nil {
				t.Error(err)
				return
			}
			defer result.Close()
			if v, err := result.Recv(); v != "result" || err != nil {
				t.Errorf("stream lost: %q %v", v, err)
			}
		}()
		go func() {
			if _, err := second(ctx, ""); err != nil {
				t.Error(err)
			}
		}()
		writer.Send("result", nil)
		synctest.Wait()
		if ran {
			t.Fatal("write has not completed")
		}
		writer.Close()
		synctest.Wait()
		if !ran {
			t.Fatal("read was never released")
		}
	})
}
