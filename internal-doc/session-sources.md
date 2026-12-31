# Conversation search and references

Issue #252 adapts the read-only Session View service and tests from
cnjack/jcode#233 at 062e8ab0a0c3097ff8c735100690d487e2eafb9e. The section
numbers in the original code refer to that proposal. The explicit selection
and untrusted-history boundary also draw on #204. Neither change requires a
second database of conversation bodies.

## Authority and scope

The recorder supplies identity. An active local workspace must still be
readable. The server accepts a task identifier, never a caller-supplied
directory. Each operation examines the current session index and checks the
file on the same open descriptor. Reject ambiguous IDs, symlink targets,
mismatched session headers, remote execution, automation records and archived
sources. Old recordings without a header depend on a unique index record.
Access changes block subsequent reads. They cannot retract data already sent
to a provider.

Local search and user-selected excerpts are available by default. The model
receives the selection only when the user sends it. The three history tools
are absent from the model catalog by default, including in full access mode.
To let a provider request other local history, explicitly set
`session_view.allow_model_access` to true in the user config and restart.
This grants access across providers within the same workspace. Manual mode
also asks before each history tool call. A project cannot grant this access.
Set `session_view.enabled` to false and restart to disable both paths.
Unattended Web runs have no history tools.

With model access enabled, a peer exposes user and assistant text and compaction
summaries. Tool arguments, raw command output, files and attachments stay
outside this projection. A model reading its own prior turns can also inspect
bounded tool details. The unfinished turn is omitted from that tool.

## Finding and selecting

Use Search conversations in the sidebar or Reference a conversation in the
composer. The empty query shows up to 20 recent sessions. Search considers
other conversations and prefers the strongest matching entry per session.
A title-only hit opens the last readable message. ASCII case folding applies
by default. JSONL remains authoritative and there is no background indexer.

Scan at most 200 candidates per page. The default is 20 hits and three seconds
of scan time after index enumeration. Files above 64 MiB, malformed entries,
an unfinished final line and partial pages have explicit coverage limits.
The cursor binds query, caller and workspace to the last consumed timestamp
and ID. Insertions ahead of that position require a new search. Moving
sessions are not a frozen snapshot. An interrupted first candidate is marked
incomplete so the next page can advance. Index enumeration still costs time
proportional to the index size.

Preview returns up to 1,600 code points from a 1-based parsed entry. The
selection uses original Unicode offsets and a version covering the full
message, position, type and time. The browser retains only that reference
with the pending draft. Compare the previous reference in the IndexedDB
transaction to reject conflicting changes in another tab.

## Sending and returning

Recheck the selection before attachment and again on the server after task
admission. On failure, keep the message editable. Only explicit send creates
a user entry. Its durable receipt includes the pointer. A paired session_read
call and result carry the selected text for this invocation. A replayed
receipt can reopen the source with a fresh check. The old text-only edit and
resend action is hidden for referenced messages because it drops attachments.
Goal commands require removal of any pending reference.

Start a branch provisions a separate conversation. The draft is attached
only to the returned session in the original workspace and account. A branch
origin is marked explicitly. Later ordinary citations cannot change the
return destination. Take back to original stages the selected conclusion
without sending it or overwriting another staged reference. It transfers
no background processes, approvals, Goals or access rights.

## Checks

- Run the sessionview, tools, command, runner, config and web Go tests and the
  component and Web suites. Include cancellation and race checks.
- Find a shared error in entries 201 and 240, add a newer session between
  pages, compare a different workspace, a stale version and a symlink.
- Select text after an emoji and CRLF, remove it, stage a branch and inspect
  both transcripts. Reload and open the source. Confirm a return stays in
  the draft until sent. Archive the source before submission and check that
  no additional inference occurs. Edit the failed item and keep it as a draft.
