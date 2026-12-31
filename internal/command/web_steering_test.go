package command

import (
	"reflect"
	"strings"
	"testing"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"

	"github.com/cnjack/jcode/internal/agent"
	"github.com/cnjack/jcode/internal/model"
	"github.com/cnjack/jcode/internal/runner"
)

func TestWebSteeringKeepsFreshToolBatch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	handlers := webContextHandlers(t.Context(), nil, &model.TokenUsage{}, 65536, 0.75, "", t.TempDir(), true)
	last := len(handlers) - 1
	if last < 1 || reflect.TypeOf(handlers[last]) != reflect.TypeOf(runner.NewSteeringMiddleware()) {
		t.Fatal("steering must run after the tool budget")
	}
	pixels := "YWJj"
	image := schema.ToolMessage("image_ref=shot", "shot", schema.WithToolName("computer_screenshot"))
	image.UserInputMultiContent = []schema.MessageInputPart{{Type: schema.ChatMessagePartTypeImageURL, Image: &schema.MessageInputImage{MessagePartCommon: schema.MessagePartCommon{MIMEType: "image/png", Base64Data: &pixels}}}}
	large := schema.ToolMessage(strings.Repeat("x", 2*agent.DefaultTurnToolResultBudget), "read", schema.WithToolName("read"))
	state := &adk.ChatModelAgentState{Messages: []adk.Message{image, large}}
	_, next, err := handlers[last-1].BeforeModelRewriteState(t.Context(), state, nil)
	if err != nil || len(next.Messages[0].UserInputMultiContent) != 1 || len(next.Messages[1].Content) > agent.DefaultTurnToolResultBudget {
		t.Fatalf("fresh pixels lost or tool result over budget: %v", err)
	}
}
