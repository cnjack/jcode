# Web and desktop message delivery

[Tracking issue #247](https://github.com/cnjack/jcode/issues/247)

## Ownership and recovery

The product composer hands off a snapshot of the text, images and browser files to the host. It clears the editor only after the IndexedDB transaction commits. An explicit draft never drains. A paused queue stays paused after Stop, reload and reconnect. Unpaused work continues on the original conversation after Stop. An acknowledged item is removed from the local queue. A failed item blocks later work until the user retries, removes it or sets it aside as a draft. Editing saves a new draft with a fresh ID.

The authenticated delivery endpoint returns a scope derived from the installation and Web principal. The scoped draft key and IndexedDB queue use the conversation ID even when the user switches projects. A sign-out clears the in-memory view. The same identity can recover on this browser origin. Neither browser storage nor local drafts are encrypted at rest. Clearing site data removes unsent work. Successfully deleting a conversation clears its queue. Browser files are stored locally before upload. Native paths must remain readable by the original executor. Files already uploaded use the existing task upload lifecycle.

## Delivery contract

1. `GET /api/chat/delivery` returns an opaque scope. A client with no working store keeps the input open.
2. `GET /api/chat/receipt?session_id=…&message_id=…` returns scope, received or missing, whether the engine is ready and whether an insertion was committed. Readiness can change before the POST.
3. `POST /api/chat` binds scope, session ID and message ID to the content. Retries must reuse the same payload. An accepted receipt means the user entry was written and synced. An interrupted process can leave an accepted prompt without a completed model call. Retrying the envelope will not execute it again. Model-side effects have no exactly-once guarantee.
4. The browser waits for task_status idle and checks receipts on recovery. Backoff reconciles missed events. Busy keeps the head. A transport loss triggers receipt lookup. An explicit service failure allows retry. Missing files and unavailable conversations remain visible. A destination is never inferred from the foreground for an existing item.
5. A text-only steer offer waits for a root interactive model boundary after tool results are recorded. It never interrupts a pending approval or injects system instructions. Without a safe boundary the message keeps its ID and falls back to a normal send. A canceled offer that has already committed is discoverable by receipt. Legacy chat clients can omit the delivery fields. Such requests do not get retry protection.

A receipt and the corresponding user entry occupy one journal line. An OS-backed session lock serializes the conditional append with rewrites. Rewinding removes user content and retains an opaque receipt tombstone. Deleting the whole session removes that journal. Recovery depends on retaining both the session and the installation identity. There is no server-side autonomous retry worker.

## Regression checks

Run the package and Web Vitest suites, then run `go test -race ./internal/session ./internal/runner ./internal/web -run 'Delivery|Receipt|Steer|Inbox|Supplement'` with isolated HOME. For manual verification, delay the completion notifier, submit a follow-up with an attachment, switch sessions and reload while paused. Resume once. Drop one HTTP acknowledgement after the server has persisted the message and compare the journal and provider request count. Offer a supplement during a multi-tool turn. Check its user role and position in the next request and after replay. Repeat without a next tool boundary to check fallback.

## Failure boundaries

The recorder publishes the installation ID using an exclusive link to a fully synced file. On a failed journal sync it rolls back the new user row and buffered system prompt while holding the session locks. It refuses to truncate if another writer changed the expected file length. The HTTP receipt check, WebSocket echo and history replay expose the same opaque row key. If the echo was also lost, the active view fetches the original transcript to recover message order. A receipt for a rewound row does not recreate the text.

An inconclusive receipt check keeps editing and deletion disabled for that item. A pending send blocks deletion until the outcome is known. The server independently rejects late submissions to deleted conversations. Retrying an expired upload uses the saved browser file again. A native attachment has no browser copy and needs a readable source path.
