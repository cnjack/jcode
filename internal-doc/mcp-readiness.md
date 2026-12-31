# MCP readiness and connection ownership

Issue #253. The Web server, desktop sidecar and interactive terminal connect
servers independently. Check the existing MCP settings page for what is
available in the selected conversation. Expand a count to see the exact
aliases. In the terminal use `/mcp` and `/mcp refresh <name>`.

## Connection lifecycle

One registry owns the live connections of a host. Configure it with a detached
snapshot. An unchanged entry keeps its client. A new entry can wait for an
explicit start (`on_demand: true`), queue for one of four discovery slots,
connect, require login or go offline. The default discovery deadline is 30
seconds after admission. A positive `timeout_seconds` overrides it. HTTP
request timeouts remain independent of the discovery watchdog.

A successful handshake publishes a fresh list of tools. Pending servers reserve
their aliases. The registry keeps raw name assignments for its lifetime.
Refreshing an entry replaces its generation. Clients no longer in the map
reject new work immediately and close after the last active call. Obsolete
handshakes are cancelled and their results discarded. Stop the parent context
to terminate active transports including stdio children.

A task-required endpoint is invoked exactly once. The SDK sends its normal
negotiated request with a task parameter. The adapter waits for that task ID
and fetches its result through the original client, including across a refresh.
On local cancellation it attempts remote cancellation on the same client for
up to two seconds. Loss of contact cannot prove that a remote job stopped.
There is no automatic retry of the invocation and no recovery across a client
process exit.

## Visibility and credentials

The Web host serializes catalog publication, rebuilds its live agents, then
announces status. A notification triggers a fresh snapshot. It never carries
old tools. A task only receives a matching effective connection. Plan mode,
project restrictions and provider billing checks still apply. Deferred tools
are available via tool search. The settings page lists the names available to
the selected session, including deferred names. The terminal publishes changes
between turns. One-shot prompts and ACP await the initial automatic connections
to preserve their first-turn contract. Use automatic startup for ACP.

Authorization is bound to the raw name, URL, transport, project, headers,
client, scopes and login identity. Legacy tokens indexed only by name cannot
establish ownership and require one new login. Login results are accepted
only if the original settings still match. Changing endpoints removes masked
secrets from an edit. Use a fresh login or enter the new credentials explicitly.

## Verification

Run `go test -race ./internal/{tools,web,command,config,tui} -run MCP` and
the Web settings tests. With two same-name tools under colliding server names,
gate one discovery and call the other in an existing session. Compare settings,
model schema, remote call counters and the final model input. Release the slow
peer and send immediately. Refresh a single server, change credentials,
switch to Plan, enable tool search, then remove the first peer. Verify the
remaining alias, old task ownership and absence of extra process launches.
Repeat at a narrow viewport. Do not put real tokens into test fixtures.
