# Scripting rootplex

Run a one-off script against a running server.

```sh
rootplex do -e 'return rootplex.session.list()'
```

Use `rootplex do task.lua` for a file. Both forms run as an action, with
`ctx` and `args` already in scope. For example, `rootplex do task.lua count=4`
passes the number 4 as `args.count`. Rootplex runs these scripts inside
the server. If a server reports a load diagnostic and does not offer the
script action, the CLI can evaluate a one-shot script in its client Lua
environment and send API requests over the same connection. This fallback
does not support event subscriptions, waits or timers. Review scripts
before use. A script can change sessions and send input to a shell with
your connection's permissions.

Client scripts and the CLI fallback limit individual results from
`string.rep`, `string.format`, `string.gsub` and `table.concat` to 1 MiB.
These operations share a 16 MiB budget per invocation. Pattern searches
accept patterns up to 1 KiB and subjects up to 64 KiB. A conservative
work estimate may reject complex patterns earlier. Use
`string.find(text, literal, 1, true)` for a plain byte search.
These limits leave trusted local configuration unchanged.

Run scripts you trust. Computation can hold the server lock between
VM deadline checks. Lua tables, persistent script state and ordinary
concatenation have no overall memory quota.

## Add a command and a shortcut

By default the server loads `$XDG_CONFIG_HOME/rootplex/init.lua`, falling
back to `~/.config/rootplex/init.lua`. Set `ROOTPLEX_CONFIG` to select a
different file. This example lets you rename the active session through
a client prompt or pass the new label directly.

```lua
rootplex.action{
  name = "rename_session",
  title = "Rename this session",
  args = { label = "string?" },
  run = function(ctx, args)
    local label = args.label
    if not label then
      label = rootplex.ui.input{ title = "Session name" }
    end
    if not label then return end
    return assert(rootplex.session.set_label{ label = label })
  end
}

rootplex.bind("ctrl+b>r", "rename_session")
```

Check the file before reloading it. A failure during loading leaves the
previous script installed. Review diagnostics for skipped shortcuts even
if the reload succeeds.

```sh
rootplex config check
rootplex config reload
rootplex actions
rootplex keymap
```

Actions accept named arguments declared with `string`, `number`, `integer`,
`boolean`, `array`, `object` or `any`. Append `?` for optional fields. You
can also supply an object schema. The action context includes the origin,
client ID and, when available, the session and block IDs. Call
`rootplex.invoke("rename_session", {label="Review"})` from another action.
The nested action sees `ctx.origin == "script"`.

Bind a Lua function directly to handle a key. Returning `true` consumes it.
An unhandled keyboard event reaches the original block. Wheel steps have
separate delivery rules described below.
Use `rootplex.unbind("ctrl+g")` to remove a binding. Named modes use
`rootplex.mode("review", {exclusive=true})` and a key such as
`"review/r"` bound to an action name.

```lua
rootplex.bind("ctrl+g", function(ctx, ev)
  if not ctx.session_id then return false end
  assert(rootplex.session.set_label{ label = "Review" })
  return true
end)
```

### Mouse wheel and trackpad scrolling

`wheelup`, `wheeldown`, `wheelleft` and `wheelright` name one step of a mouse
wheel or trackpad scroll. They take modifiers like any other key:

```lua
rootplex.bind("ctrl+wheelup", "grow_pane")
rootplex.bind("ctrl+wheeldown", "shrink_pane")
```

The example assumes you defined the `grow_pane` and `shrink_pane` actions.
The physical names `[WheelUp]`, `[WheelDown]`, `[WheelLeft]` and `[WheelRight]`
also work. For example, `ctrl+[WheelUp]` and `ctrl+wheelup` refer to the same
binding. Both report `ev.keybinding` as `ctrl+wheelup` in a Lua handler.

The client turns scrolling into steps and reports the pane under the pointer,
so `ctx.block_id` can differ from the focused pane. Clients without wheel
support ignore these bindings. An unbound step or a step declined by all
handlers never reaches the program through `client.key`. See the
[protocol guide](protocol.md#wheel-shortcuts) for client support and delivery.

## API calls

Calls return a result or `nil, error_message`. Use `assert` to stop on a
failure or inspect both values to recover.

| Function | Behavior |
| --- | --- |
| `rootplex.call(method, args)` | Calls a control method with explicit IDs. |
| `rootplex.bindings()`, `rootplex.modes()` | Return copies of the shortcuts and modes declared so far in the current script layer. |
| `rootplex.log(...)` | Write a diagnostic from local configuration to the server log. |
| `rootplex.exec(argv, options)` | Run a program directly from local configuration. The optional `cwd` and `stdin` fields set its working directory and input. Results include `ok`, `code`, `stdout` and `stderr`. |
| `rootplex.session.view{}` | Calls a session method with the current session as a default. Other session methods use the same syntax. |
| `rootplex.block.call("size", {})` | Calls a method on the current block. Supply `session_id` and `block_id` to address another block. An optional full creator name before the method constrains the block type. |
| `rootplex.client.inspect{}` | Uses the current client ID for methods accepting that field. |
| `rootplex.client.queue(name, args)` | Returns an ordered action to the invoking client after a successful action. The client decides which actions it supports. |
| `rootplex.server(name)` | Returns `call`, `session` and `block` helpers for a server the invoking client advertised. Pass explicit IDs. List names with `rootplex.servers()`. |
| `rootplex.ui.pick{title="Theme",items={"Light","Dark"}}` | Returns one ID or a list with `multiple=true`. A cancelled prompt returns `nil, "cancelled"`. |
| `rootplex.layout.block(spec)` | Builds a layout leaf. Combine two layouts with `rootplex.layout.horizontal(0.5, a, b)` or `vertical`. |
| `rootplex.json.encode(value)`, `rootplex.json.decode(text)` | Convert JSON-compatible data. Cycles, mixed list and object keys and nonfinite numbers fail. Empty Lua tables encode as objects. |

Only trusted local configuration can run `rootplex.exec`. Checking a file
also evaluates its top-level code. Put launches inside an action to defer
them until invocation. Program output is limited to one MiB per stream.

## Listen for events

Run this file with `rootplex do --all --for 1m watch.lua`. The command
exits after the next session is created or after a minute.

```lua
rootplex.on("session_created", function(ctx, event)
  if event.session.session_id == ctx.session_id then
    rootplex.stop(0)
  end
end)
```

`--all` subscribes to events across sessions. Without it, use `--for` to
stay attached to the selected session. A client script sees events within
the connection's subscription. Listen to `block_event` for the envelope,
or a name such as `bell` for its payload. The callback receives
`ctx.origin == "event"` and any associated `session_id`, `block_id`,
`creator_name` and `client_id`. Configuration listeners run without a
client identity. Keep callbacks short. Each script processes callbacks
in order and buffers up to 128 pending events.

Use `rootplex.wait("block_closed", {block_id=ctx.block_id}, 3)` to wait for
a matching event inside an action. It returns the event and its context,
or `nil, "timeout"`. A filter can also be a function of `event, ctx`.
`rootplex.sleep(0.2)` pauses for a fraction of a second. Both waits let
other clients continue working. Actions have a 30-second budget. Key
and event callbacks have five seconds.

For delayed work in a client script, call `rootplex.after(seconds, fn)`
or `rootplex.every(seconds, fn)`. Both return a timer with `:active()`
and `:cancel()`. A repeating timer waits for the callback to finish
before it starts the next interval.

## Program resume

Use `rootplex config check` to list resume rules, or add `--json` to inspect
the accepted commands and options. Eight programs have built-in rules for
authenticated reports. [Antigravity CLI](osc.md#antigravity-cli) uses a
separate opt-in rule, enabled by `rootplex.set("resume.trust.agy.detect", true)`.
To disable a rule, restrict its working directories,
or stop retaining an option, put the corresponding line in `init.lua`.

```lua
rootplex.set("resume.trust.codex", false)
rootplex.set("resume.trust.claude.dir", "/Users/me/Projects/**")
rootplex.set("resume.trust.claude.flags.--verbose", "drop")
```

Custom `rootplex.trust` rules require a name, an absolute executable path
and an absolute working directory. Review the directory contents and
allowed arguments before adding one. Client scripts cannot add trust rules.
The server checks current rules again when restoring.
See [terminal reports and program resume](osc.md) for examples, permitted
flag values and opt-in detection of foreground programs.

The settings form is useful for sharing a configuration. This example
accepts an executable followed by `resume` and one UUID in a single directory.

```lua
rootplex.set("resume.trust.editor", {
  command = {"/opt/tools/bin/editor", "resume", rootplex.match.uuid},
  dir = "/Users/me/Projects/notes"
})
```

Use a list of directories for multiple roots. An entry ending in `/**`
also includes descendants. Commands can use bare names when the server
can resolve them on its own PATH. The settings form accepts `detect`,
`except`, `flags` and `env` under the same restrictions as `rootplex.trust`.
Use `rootplex.set("resume.trust.editor", false)` to remove that rule.
Unsupported constraints or omitted directories leave the rule disabled
and add a diagnostic. Check warnings after editing shared settings.

## Named servers

Declare connection targets at the top level of your local configuration.
The client tries multiple addresses in order.

```lua
rootplex.host{label="build", endpoint="https://build.example.org"}
rootplex.host{
  label="lab",
  endpoints={"lab.example.org", "unix:///tmp/lab-forward.sock"},
  icon="desktopcomputer"
}
```

Use `rootplex hosts --json` to check the effective list and any warnings.
Run `rootplex -S build ls` to use a saved target. Socket paths refer to
the machine making the connection.

The server derives a stable ID from the label. Set `id` to a fixed
`host:<uuid>` to retain that identity through renames. Changes made through
`hosts.put` override the matching declaration. Removing a declared host
hides it until a put restores the same ID. These changes live in
`hosts.json` in the server's state directory. The Lua file stays untouched.
