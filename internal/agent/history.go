package agent

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"

	"github.com/cnjack/jcode/internal/tools"
)

// TruncateStr takes a character limit and always returns valid UTF-8.
func TruncateStr(s string, maxLen int) string {
	if maxLen < 0 {
		maxLen = 0
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
	}
	n := 0
	for pos := range s {
		if n == maxLen {
			return s[:pos] + "..."
		}
		n++
	}
	return s
}

// DrainBgNotifications injects any completed background task results into
// the conversation history so the agent is aware of them on the next turn.
func DrainBgNotifications(bm *tools.BackgroundManager, history []adk.Message) []adk.Message {
	notifs := bm.DrainNotifications()
	if len(notifs) == 0 {
		return history
	}
	var sb strings.Builder
	sb.WriteString("<background-results>\n")
	for _, n := range notifs {
		fmt.Fprintf(&sb, "[%s] %s — %s\n", n.TaskID, n.Status, TruncateStr(n.Output, 500))
	}
	sb.WriteString("</background-results>")

	// Background output is derived data. Never classify it as a user
	// instruction or count it as a user turn during replay.
	history = append(history, schema.AssistantMessage(sb.String(), nil))
	return history
}
