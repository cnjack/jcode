# Session spending and request admission

The context indicator reports the last prompt and the available context size.
Session spending adds independent inference attempts, including workers that
finish after the foreground response. Usage in Settings aggregates the same
events. The two numbers can move in opposite directions after compaction.

## Ownership

- The recorder keeps one ledger per current conversation. Each turn captures
  the pointer, a run ID and a way to bind a charge to the current Goal.
  Detached workers keep the original ledger. A replaced Goal cannot receive
  late charges. A title has no user turn and does not advance the turn count.
- The Chat Completions and Responses adapters admit and settle requests.
  The final cumulative usage chunk is a single report. Errors and retries are
  separate attempts. Source labels distinguish the agent, delegated work,
  workflow, team, title, reviewer and compaction. Existing token trackers still
  drive current context, live notifications and soft reminders.
- The existing usage/events.jsonl file holds one event per call. Call IDs
  deduplicate replay and turn IDs group workers. Older aggregate rows still
  represent one turn each. No prompt, message, output or authentication data
  belongs in this file. Recent details are bounded to 50 calls.

## User controls

Open Context capacity to inspect recent requests and set the session token
limit. Zero removes the cap. Changes use the authenticated task endpoint
GET or PATCH /api/tasks/{id}/budget. Only detail=1 requests the recent log.
A user change is acknowledged after the private limits/{id}.json file is
replaced or removed. A missing setting means unlimited. An unreadable cap
blocks requests until repaired. Existing reminder and continuation settings
are independent.

Each request reserves its serialized byte estimate divided by four, rounded
up, plus the supplied output allowance or 1,024 tokens when unspecified.
The ledger compares the estimate plus settled and pending usage with the cap
under one lock. A denied request never reaches the provider. Cancellation
releases its estimate. A late report still settles once. A successful
unmetered request uses byte estimates. An unreported failed attempt has
unknown usage. The UI displays both cases separately. Raising the cap leaves
the next submission under user control.

Prices use the exact provider, endpoint and model in the bundled registry.
Missing or inconsistent usage or cache rates leave the cost unknown. The
priced subtotal excludes these calls. Subscriptions, custom gateways,
discounts and independent provider billing are outside this estimate.

Admission covers a single local session engine. Several independent processes
opening the same session do not coordinate in-flight spending. The append log
does not know the final cost of a request interrupted by process death.
Provider totals may exceed the estimate. Further calls pause when the known
usage exhausts the budget. Read, stop and recovery remain available.

## Verification

Start with an isolated HOME. Run the ledger race tests, the model and web
SessionBudget tests and the spending panel tests. Repeat three reported
calls of 1,000, 1,100 and 1,200 tokens with duplicated stream usage. Set a cap
of 3,300, attempt a fourth call and restart. Check the provider still saw
three requests. Raise the cap, submit two workers, a retry and an unmetered
call. Check both global and session totals against the provider request log.
Run a long session across compactions and verify the summaries count as
requests of the originating turns.
