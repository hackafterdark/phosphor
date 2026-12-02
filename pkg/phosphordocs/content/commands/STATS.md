# The `/stats` Slash Command

The `/stats` slash command opens the usage statistics dialog, which displays token consumption and model usage data.

---

## Usage

```
/stats
```

---

## Behavior

- Opens the usage stats dialog, which shows total tokens used, request counts, and per-model breakdowns.
- Press `t` in the dialog to switch to the tools panel: top tools called and
  top programs run via bash in the selected time range. If you notice the
  same tool or command on the list over and over, those are the entries to
  add to `permissions.allowed_tools` / `permissions.allow_commands` to stop
  being prompted for them.
- If the dialog is already open, it brings it to the front.
- Data is loaded asynchronously via `LoadUsageDataMsg`.