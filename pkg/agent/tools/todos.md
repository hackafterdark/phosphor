Manage a structured task list for multi-step work. Each task has a pending/in_progress/completed state. Keep exactly one task in_progress at a time. Before ending the turn, update statuses to match the actual state. Mark a todo completed only when its work is verified done. If work is blocked or unfinished, leave its todo pending and state the blocker in your final response. Skip for simple or single-step tasks.

<when_to_use>
Use this for any task that takes more than one step or touches more than one file. Create the full list up front, then update statuses as you work. Do not call it for a single-step request that needs no tracking.
</when_to_use>

<parameters>
- `todos` (required): the complete updated list. This replaces the entire current list, so include every item (done and not), not just the ones you changed.
  - Each item is an object with:
    - `content` (string, required): what needs to be done, in imperative form (e.g. "Run the test suite").
    - `status` (string, required): one of `"pending"`, `"in_progress"`, or `"completed"`.
    - `active_form` (string, required): present-continuous label shown while in progress (e.g. "Running tests").
</parameters>

<rules>
- Exactly one item may be `"in_progress"` at a time.
- Pass the full list on every call; omitted items are removed.
- Only mark `"completed"` once the work is verified done, not just started.
</rules>

<example>
{
  "todos": [
    { "content": "Read the failing test output", "status": "completed", "active_form": "Reading test output" },
    { "content": "Fix the off-by-one in the parser", "status": "in_progress", "active_form": "Fixing the parser" },
    { "content": "Re-run the full suite", "status": "pending", "active_form": "Re-running the suite" }
  ]
}
</example>