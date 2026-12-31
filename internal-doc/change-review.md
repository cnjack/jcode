# Review lines and verify changes

## From a conversation

1. Open **Changes → Review lines** in a local Git session. Existing previews remain available. Choose a file and select a line with a click or Enter. Save the comment with Ctrl/Command + Enter. Up to 20 comments belong to one conversation in this browser profile. They share the outbox's installation and session scope. Clearing site data clears these unsent notes.
2. Refresh after external changes. Expand the original excerpt and select a new line explicitly if the version changed. A rename, duplicate line or index-only change cannot silently move a note. Discard individual notes as needed.
3. Create a draft, check it, then send from the outbox. This sends comments, locations and quoted lines to the session's model. Publishing a PR or a comment on a hosting service is separate. Keep sensitive code out of drafts sent to external providers.
4. Use the existing approved foreground execute tool to run a recognized check such as `make test` or `go test ./...`. Refresh to compare results with the current revision. A nonzero exit is a failed check. Commands outside the recognizer, interrupted runs without an exit status and background jobs have no recorded verdict.

## Invariants

The changes API only returns an actionable revision for a complete, supported snapshot of a live local session. Linked workspaces use the base chosen at creation. The revision covers the branch, HEAD, index and visible diff. Ignored files, environment variables, dependencies and external services can change independently. Re-run checks when those change. The last eight observations in the final MiB of session history are available. Observations grant no permissions. Human review, Git's tracked diff check and execution results are distinct.

The browser stores the original excerpt and both sides of the hunk locally. It verifies the exact path, row numbers, text and revision before drafting. Chat admission checks the bound revision again before starting new work. A stale message returns to review. An accepted message retains its delivery receipt across retries. Editing after admission still requires the normal file freshness checks.

## Group edits

An optional `changes` array on `edit` accepts 1–16 local text operations with a 4 MiB budget. Use it alone. The four actions are create, edit, move and delete. Read existing sources first. Use existing parent directories, disjoint paths and unoccupied destinations. Approval covers the whole request. The agent must inspect a partial result before deciding what to do next.

JCode orders file locks, validates the group before writing, checks originals again at publication and installs each new file without overwriting another writer. A failure stops publication and attempts reverse-order rollback. A changed replacement is preserved for manual recovery. Read the per-path report and inspect any named retained originals. A filesystem without hard links can reject publication. This is cooperative concurrency control. Concurrent external readers may see an intermediate state. After a process or machine crash, compare the working tree and sibling `.jcode-*` files before continuing. Git's index is untouched.

## Acceptance

Use two files with duplicate text. Leave three notes, remove one, then rename a file and shift the duplicate lines. Check the retained excerpt and reattach by hand. Change the index between drafting and sending. Confirm no new provider call until the draft is corrected. Send once and verify the two comments. Run a passing check, edit the tree and refresh to see it expire. Repeat with a failing check, a narrow window and keyboard input. In a disposable project test all four edit actions together, first with a duplicate destination, then with approval declined, then with approval granted. Compare source bytes, destinations and the index. Exercise an injected failure and a concurrent external replacement in the edit group tests.
