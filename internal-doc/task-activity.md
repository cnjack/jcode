# Session activity and delegated work

An interactive session owns one task manager for the lifetime of its execution environment. Rebuilding an agent or switching the foreground conversation must not discard or relaunch workers. The manager exposes the same activity view to Web and the task tools. A workflow keeps its scheduler, commands keep their executor, and teammates keep their mailbox. Attach only sources that exist for that transport.

## Identity and delivery

- A parent model call ID identifies an invocation in the current batch. A fresh child ID identifies the actual worker. Nested workers retain their immediate parent ID. Names are display strings. A reused provider step ID is disambiguated with the child’s step ordinal.
- Lifecycle events include a monotonically increasing per-child sequence. Tool progress and token updates are ephemeral. The most recent 32 step previews support reconnect. The client merges missing ordinals without regressing a completed step or worker. An early child may finish before a visible parent row is released. Bind it by its explicit activity ID. Leave ambiguous progress unattached.
- The session journal links child start and result to the parent. In-memory outputs, pending approvals and worker handles are live-session state. Reopening a journal after process exit does not recreate a worker. The activity endpoint never activates, resumes or focuses a session.
- Read the list at `GET /api/tasks/{id}/activity`, fetch the output with `GET /api/tasks/{id}/activity/{child}` and request cancellation with `POST /api/tasks/{id}/activity/{child}/stop`. Teammate control remains in Team. Only summaries go into the list. Output is retrieved explicitly. The completion reminder carries status and ID only.

## Admission, cancellation and retention

Interactive root delegation supports `run_in_background`. Synchronous calls remain the default. Nested and unattended delegates have no asynchronous option. A child cannot stop its siblings. An approved background grant lasts across normal turn completion. Entering Plan cancels write-capable delegates and blocks new write-capable admissions. Stopping a parent run cancels its delegates. Session teardown also stops background commands. A TUI resume refuses to reuse the recorder if previous workers are still draining.

Reserve the slot and store the cancel function under the same lock. Stopping keeps the slot until the worker returns. Run observers outside the lock. Workflow fan-out has its own concurrency policy. The subagent settings `max_parallel` and `max_completed` default to 4 and 32. Completed command logs have separate retention. Waiters hold references to admitted children, so eviction during a wait cannot change its answer.

Use `task_get` with `task_id` for one item or `task_ids` for up to 64 unique delegated or flow tasks. The default returns immediately. Use `wait=any` or `wait=all` with a bounded `timeout_seconds` (default 30, maximum 120). Timeout returns the current state. Failure and cancellation are terminal. A still-running task is never a successful delivery. Plan includes lookup and list. The model needs normal mutation approval for `task_stop`.

## Regression checks

1. Start two workers named review with the same provider step ID. Read LEFT and RIGHT respectively. Alternate delays and check the contents, activity rows and expanded history before and after reload.
2. Hold one delegation for approval. Confirm the other can finish and that the pending count survives reload. Deny, then repeat with a one-time grant. Check that no unapproved child is launched.
3. Set the limit to one and race 16 submissions. Hold the winner in cancellation and verify no replacement is admitted before it exits. Test waiting for all with one failure and one delayed result.
4. Let a background task outlive its parent turn, switch sessions, reconnect and stop it by child ID. Check isolation, one terminal notification, retained results and no second inference. Confirm unsupported transports omit the asynchronous parameter.
