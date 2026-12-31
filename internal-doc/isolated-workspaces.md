# Isolated task workspaces

## Start and return

From a new task at the root of a local Git repository, choose **Isolated workspaces** in the branch picker. In a conversation use **+ → Isolated workspaces**. Check the base commit and the counts for staged, unstaged and untracked paths. These changes stay in the source project. Set an unused branch name or leave it blank for a generated name. No remote is contacted for delivery.

Creating a task opens a fresh chat at the linked checkout. To continue a discussion, opt into an editable draft of up to the last six visible user and assistant messages (6,000 characters). Review it before sending. Attachments, tools, permissions and hidden messages are not copied. The source session stays in history. **Back to source project** opens a fresh chat there. Reopen the same picker in the source project after a restart to find branches, paths and reviews.

The feature separates edits in trusted local projects. Git objects, refs and repository configuration are shared. Normal interactive commands have the same approval policy and OS privileges as any local task.

## Flow

Use an explicit isolation option for each independent editing step. For example, in a workflow body:

```js
return await parallel([
  () => agent("Try the parser fix in src/parse.go", { agentType: "general", isolation: "worktree" }),
  () => agent("Try the call site fix in src/main.go", { agentType: "general", isolation: "worktree" }),
])
```

Each step starts at its inspected HEAD. Isolated editing agents have read, edit and write inside the checkout. The read tool can list directories without a shell. Shell commands, Git metadata and symlinks are unavailable. The workflow result includes local locations. The standalone workflow command lists retained paths separately from its JSON result. A missing commit, unsupported environment or failed creation stops the isolated step. No step falls back to editing the original.

## Inspect and keep

Choose **Review changes** for the diff from the recorded base including local changes. **Check tracked diff** runs Git's whitespace and conflict-marker check on tracked paths. It does not run the project's test suite. **Mark reviewed** records a personal decision for the text snapshot. Refresh after an external edit. The recorded revision includes HEAD, the diff and staged file identities. Conflicts or partial snapshots block acceptance. Binary changes cannot receive a text review.

After switching branches or detaching HEAD, ordinary chat can still help restore the original branch. Restore it before recording evidence or recycling. Keep is the default. To recycle, leave the workspace, stop its tasks and terminals, then use the source project's picker. JCode checks the original Git directory, branch, registration, owner marker and in-use locks. It refuses changed, ignored or untracked paths, in-progress Git operations and new commits absent from remote-tracking branches. Remote-tracking information is local and may be stale.

Recycling moves the checkout into the managed recycled directory. It retains the branch and disk contents. **Restore** reverses this move. Neither operation pushes, merges, prunes or deletes a branch. A move interrupted after Git completed is reconciled when reopening the list. An incomplete creation or changed owner is shown for manual inspection. Compare the disclosed path to `git worktree list --porcelain` before making any manual repair.

## Verification

Use a temporary repository with staged and unstaged edits to the same path and a private untracked file. Save its branch, HEAD, index bytes and file contents. Run both paths above with two different edits to the same tracked file. Restart, inspect both outputs and compare the original bytes. Record a review and a check, change only the staged contents, then refresh. Both results should expire. Cause a merge conflict in the other tree and check that recycling fails. Recycle and restore an unrelated clean tree and confirm its branch and path. Run the worktree package and the worktree tests in the web and tools packages under the race detector.
