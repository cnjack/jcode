# Conversation checkpoints

[Acceptance and measurement](https://github.com/cnjack/jcode/issues/249)

## Lifecycle

The runner creates one history capture per root invocation. A model hook can propose one replacement for the original input. Subsequent steps keep the latest tool results, steering input and continuation history. A shared middleware instance never owns another task's history. TUI, ACP and Web all apply the same committed replacement before appending new events.

A checkpoint covers completed turns up to a user boundary. The last two user turns, including their tool groups, remain intact. The first request, attachments and explicit user limits or corrections are retained in source order. This is a conservative language heuristic. It can miss implicit constraints or keep an unnecessary quotation. Authorization still comes from the tool approval and session policy layers. The assistant summary cannot grant permissions.

The compact entry stores a version, relative user ordinals, a source digest and estimated sizes alongside its summary. Recording validates against the journal under the recorder mutex and syncs before the runner adopts the replacement. Unknown versions, invalid ordinals, mismatched inputs, orphaned tool results and incomplete summaries leave the earlier state intact. The raw transcript is unchanged. Old compact entries remain readable but cannot recover source boundaries that were never recorded.

## Capacity and recovery

The context limit resolver applies overrides before catalog defaults. Reserve up to 20,000 tokens or one quarter of the configured window for output. Message and tool estimates are approximate. They do not substitute for billing or a provider tokenizer. The middleware refuses an oversized summary input, a non-shrinking result or a retained view that still cannot fit. Select a larger window, reduce tools or shorten the request before retrying. HTTP 413 is handled as a body limit separately from a provider's token limit.

The existing composer capacity control shows the covered range, retained turns and active tasks. After restart the total can be unknown. Only opening the control requests validated checkpoint metadata. Source text comes from the active transcript. The smaller-window confirmation estimates instructions and tools using the current configuration, which can change after switching.

## Verification

Use an isolated HOME. Run Go tests for agent, session, model, runner, web and command, plus both product Vitest suites. Exercise two restarts in a 44-turn conversation on all three transports. Omit the first constraint from generated summaries and inspect every regular request for the first and newest inputs. Rewind before the first checkpoint. Test a partial tool batch, cancellation, a truncated summary and a small model whose tool schema exceeds available input. Confirm the original task can continue after switching back.
