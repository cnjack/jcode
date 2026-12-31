# Waiting before an automation or a named Flow

Issue #254. Choose **Automations → New automation → Wait before running**.
Leave it closed to start normally. A conversation-bound wait is also visible
above that conversation's composer. The card shows the project, selected
model, execution mode, deadline, destination and last confirmed step. The
receipts section retains the current record and ten previous gated runs per
automation, including those that never created an agent session.

## Entry contracts

Set `wait` in the automation definition or in the literal metadata of a named
Flow. Use an automation prompt such as `/inspect` to start that Flow.

```js
export const meta = {
  name: 'inspect',
  wait: {kind: 'event', event: 'build.ready', timeout_seconds: 3600}
}
return await agent('Summarize the current build')
```

- Approval uses `{"kind":"approval"}`. Changing the destination, provider,
  account or credentials invalidates the original decision. Rechecking access
  replaces the wait ID. The user must approve the new preview separately.
- A timer uses `{"kind":"timer","seconds":60}`. The delay must be shorter
  than the timeout. The scheduler checks timers on startup and every 30
  seconds. A sleeping machine can wake late. Expired work stays expired.
- Events require an exact name and the current pair of IDs. Read the
  checkpoint in `GET /api/automations/{id}` under `state.checkpoint`.
  Send a JSON body to `POST /api/automations/{id}/wait` on the same trusted
  local control plane. Remote bindings require the normal bearer token.
  Do not give third-party webhook senders the server's access token.

```json
{
  "run_id": "<current run>",
  "wait_id": "<current wait>",
  "action": "signal",
  "event": "build.ready",
  "event_id": "build-401"
}
```

A stale or competing decision returns HTTP 409. Read state again. The other
actions are `approve`, `reauthorize`, `query` and `cancel`. All require the
current run and wait IDs. The default timeout is 24 hours, with a maximum
of 31 days. A Flow and its automation must agree on the kind and options.
A changed script needs a new run. Resolve skill name conflicts first because
the product checks skill slash commands before workflows.

## Optional receiver

Configure a named endpoint in the user's local `~/.jcode/config.json`.
Keep these settings out of a repository. Only an approval gate on the
automation itself may select a receiver, for example
`{"kind":"approval","receiver":"tickets"}`. A Flow cannot select it.

```json
{
  "automation_receivers": {
    "tickets": {
      "url": "https://service.example/jobs",
      "token_env": "MY_TICKET_TOKEN"
    }
  }
}
```

Use an HTTPS endpoint or a numeric loopback HTTP address for local tests.
The optional environment variable is resolved by the host. The endpoint
receives one POST with opaque `request_id`, `run_id`, `step_id` and
`attempt_id`. It receives no prompts, file contents or model credentials.
Implement deduplication by request ID at the receiver. Persist the outcome
before responding. A successful HTTP response must include the same
`request_id` and a `status` of `completed`, `unchanged`, `failed` or `pending`.

Only a confirmed completion continues to the model. Unchanged is a distinct
terminal outcome. Lost, pending, redirected, mismatched or unreadable
responses expose **Check result**. This issues GET on the original endpoint
with `/{request_id}` appended. A missing result remains uncertain, including
when the process died between persisting intent and sending anything.
Restore the original receiver settings to query after a credential change.
Cancellation stops subsequent steps. It cannot undo a request already sent.

## Ownership and recovery

One cross-process store transaction claims a run and writes its wait. A
scheduled one-shot disarms on claim. Manual and disarmed waits are serviced
before schedule filtering. The general store lock is never held during
network I/O. A per-automation advisory lock covers each decision and active
continuation. Process death releases that lock. Parked runs hold no engine
or execution slot and prevent a second run of the same automation.

Only the process persisting a fresh sending intent can submit the POST.
Recovery of that intent enters the uncertain state. Recovery of a confirmed
receipt can start the pending engine step. A running engine whose owner
disappeared becomes interrupted. The system cannot reconstruct arbitrary
JavaScript state or infer outcomes of actions inside a model turn. Inspect
the conversation and external service before starting another run.

Per-turn Flow grants match one source revision and can be consumed once.
If the agent never completes that workflow the run reports an error.
Bindings are checked again with the engine's current configuration. The
public projection omits all private binding digests.

## Verification

Run the Go race tests for `internal/automation`, `internal/flow` and
`internal/web`, then the Web automation tests. The recovery test kills a
subprocess before and after intent and before and after recording a receipt.

In an isolated home, start a counting receiver, create a manual approval
automation and restart while waiting. Approve, wait for the server to
record the POST, kill the client before the response, restart and query.
Expect one POST, one GET with the same ID and one model turn. Run again and
cancel. Restart and confirm no new submission. Repeat with a changed
provider, timer, external event, modified Flow and interrupted model call.
