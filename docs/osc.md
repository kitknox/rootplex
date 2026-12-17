# Terminal reports and program resume

rootplex passes PTY output to libghostty-vt. The server uses its callbacks
for terminal metadata, notifications, shell integration and program status.
For authenticated resume hints it processes the complete OSC body supplied
by the library. Each terminal block keeps its own records.

## Resume a program after a server restart

Three conditions need to hold.

1. The program sends a valid [OSC 7577 revision 0.5 report](https://control-codes.page/proposals/osc-7577/), or an explicit detection rule matches a foreground program.
2. A built-in rule or a rule in the server's local `init.lua` approves the running executable,
   the entire restart argument list and the working directory.
3. The server saves the session during orderly shutdown with restoration
   enabled. At restart it checks the private state file, account, rules,
   directory and executable again.

### Built-in rules

The eight default rules use programs on the server's PATH and require a
report from the matching executable in the pane. None enables automatic
foreground detection. The program must have a valid session identifier.

| Restart command | Optional setting retained from the process |
| --- | --- |
| `claude --resume <uuid>` | `CLAUDE_CONFIG_DIR` |
| `codex resume <uuid>` | `CODEX_HOME` |
| `copilot --resume <uuid>` | None |
| `crush --session <uuid>` | `CRUSH_DATA_DIR` |
| `gemini --resume <uuid>` | `GEMINI_CLI_HOME` |
| `opencode --session <id>` | `OPENCODE_DB` |
| `pi --session <uuid>` | `PI_CODING_AGENT_DIR` |
| `vibe --resume <uuid>` | None |

An `id` contains 1–128 ASCII letters, digits or underscores. For programs
with option rules, the server builds the additional argument list from
the live process. It discards positional prompts and old session selectors.
An unknown option prevents that rule from approving the launch. Retained
options can include permission and automation settings. Keep the server's
PATH and project directories trusted. Private session state can contain
retained arguments and application paths.

Inspect the full lists using `rootplex config check --json`. To disable one
rule, put `rootplex.set("resume.trust.codex", false)` in `init.lua`, replacing
`codex` with its name. To limit a rule to a project tree, use
`rootplex.set("resume.trust.codex.dir", "/Users/me/Projects/**")`.
Reload with `rootplex config reload`. A rule for an unavailable executable
stays inactive until the program is installed and the rules are reloaded.

### Codex

Codex can report the absolute path to its native executable. Rootplex
checks this path against the server installation, including the native
binary bundled with the npm launcher. It accepts the optional trailing
`--no-daemon` switch. Use a saved local chat in a direct terminal.
Codex can withhold a report for an empty chat, a remote session or when
its permissions allow it to modify its own installation.

### Claude Code

Install or update the SessionStart hook on the server with
`rootplex skill setup --agent claude --hooks`. This also installs the
Rootplex guide. Run it with the same `CLAUDE_CONFIG_DIR` as Claude Code
if you use a custom location. Start Claude Code in a new Rootplex pane
with the updated server and CLI on PATH.

The hook reads the session UUID from Claude Code and writes a signed
report to the pane's PTY. The server checks the live Claude executable
and trust rule as for any other report. The conversation must have been
saved by Claude Code before it can be resumed. If no record appears,
check that `rootplex skill status --agent claude` shows the hook as installed
and that `command -v rootplex` in the pane finds the updated CLI. A
SessionStart hook failure can leave the pane without a resume record.

### Antigravity CLI

Run `rootplex skill setup --agent agy` to install the guide in
`~/.gemini/config/skills/rootplex/`. Add `--hooks` to inject the guide
into new conversations through a SessionStart handler in
`~/.gemini/config/hooks.json`. For project scope, add `--project`.
The guide then shares `.agents/skills/rootplex/` with other agents and
the hook lives in `.agents/hooks.json`. Use the same scope with
`rootplex skill status --agent agy` or `rootplex skill remove --agent agy`.
Removing a shared guide affects all agents using it. In a running CLI,
use `/skills reload` to refresh skills and `/hooks` to inspect hooks.

Antigravity resume is **off by default**. On macOS and Linux, Rootplex
can identify the saved conversation open in a foreground `agy` process.
This works without installing an agent hook. It applies to the CLI only.

1. On the server machine, check that `agy --version` works and the server
   has the same `agy` executable on its PATH. Keep session restoration
   enabled. If you just upgraded Rootplex, restart the server once to
   load the new binary.
2. Add this line to [the server's init.lua](server.md#lua-configuration),
   usually `~/.config/rootplex/init.lua`.

   ```lua
   rootplex.set("resume.trust.agy.detect", true)
   ```

3. Run `rootplex config check` and then `rootplex config reload`.
   Start `agy` directly in a Rootplex pane. Open a saved conversation or
   start a new one and wait for Antigravity to save it. Leave it in the
   foreground.
4. From another terminal, find the session and block IDs and check the
   selected record. Replace `SESSION` and `BLOCK` with those IDs.

   ```sh
   rootplex ls --short=false
   rootplex block ls -s SESSION --short=false
   rootplex block call program_resume_records -s SESSION -b BLOCK
   ```

   Look for `program = "agy"`, `source = "detected"` and both `trusted`
   and `chosen` set to true. When ready to stop all panes, run
   `rootplex server stop`, wait for shutdown, then `rootplex server start`.
   Rootplex runs `agy --conversation <uuid>` for the selected conversation.

Rootplex checks each foreground process for one open `presence/<uuid>.lock`
under `~/.gemini/antigravity-cli` and verifies that `conversations/<uuid>.db`
exists there. Idle tabs can close their database handles while retaining
their locks. Rootplex never reads the conversation contents. A blank
session, multiple active locks in one process, a different storage layout,
an unreadable process or an intervening wrapper can prevent detection. This layout was tested with Antigravity CLI 1.5.31 on macOS.
If the record is untrusted, check `untrusted_reason` and try plain `agy`.
Print mode, remote agents and unlisted options are unsupported.

To turn off Antigravity resume, remove the line or change `true` to
`false` and run `rootplex config reload`.

### Custom rules

This example permits an editor with a
fixed subcommand, two possible profiles and one optional switch. Replace
the paths with existing, trusted paths on the machine running rootplex.

```lua
rootplex.trust{
  name = "project editor",
  path = "/opt/tools/bin/editor",
  cwd = "/Users/me/Projects/notes",
  args = { "resume" },
  bare = true,
  flags = {
    ["--profile"] = { "writing", "review" },
    ["--read-only"] = true
  }
}
```

Run `rootplex config check` and `rootplex config reload`. An inaccessible
project directory or executable produces a warning and deactivates that
rule. Reload after restoring access. Other sessions can still start.
The directory includes descendants after resolving symlinks. Set
`exact_dir = true` to permit only the directory itself. Choose a subtree whose
contents you trust. A program may execute files, plugins or configuration
found there. Keep the executable and its containing directories protected.

- `args` is the sequence following the executable. Strings match exactly.
  `args = { "resume", { match = "uuid" } }` accepts a single UUID after
  `resume`, with 8-4-4-4-12 hexadecimal digits and hyphens. Omit `args`
  to require no positional arguments. Use `{ match = "id" }` for an identifier
  as defined above. With no `flags`, no further arguments
  are allowed.
- Each listed flag can follow that sequence at most once. A boolean
  `true` allows a switch without a value. A list allows exactly one of the
  given strings, written as `--profile review` or `--profile=review`.
  These checks apply to the **reported restart command**.
- The executable normally has to be reported by its full path. With
  `bare=true`, its basename is also accepted if lookup on the server's
  PATH reaches the same executable. A different binary with the same
  name fails. The owner process must itself be running that executable.
  Interpreted scripts can therefore fail the identity check. An intervening
  non-shell process prevents a direct restart that would skip the wrapper.
- `except = { "run", "exec" }` disallows either word as an argument of
  the running program or its reported command. The rule stays inactive for
  a process whose original arguments cannot be checked. Changing the
  exclusion list cancels any launch saved under the old list.
- `restart = { "resume", "last" }` replaces all arguments after the executable
  with a fixed list once every check passes. An empty table means no
  arguments. Without this field, the approved command is preserved.
  If the commands differ, `reported_command` contains the original and
  `command` contains the approved launch.
- `env = { NOTES_PROFILE = { "work", "review" } }` requires that setting
  in the program's launch environment and restores its value. Every named
  setting must be readable and match an allowed literal. The server checks
  its original launch data for directly started programs and asks the OS
  about shell jobs. A protected process may have no readable environment.
  This option accepts up to 16 uppercase application names ending in
  `_PROFILE`, `_WORKSPACE`, `_PROJECT`, `_LANGUAGE`, `_COLOR`, `_THEME` or
  `_REGION`. System and runtime prefixes are reserved. Values start with
  an ASCII letter or digit and can include letters, digits, dots, hyphens
  and underscores, up to 128 characters. Use only nonsecret labels.

Inspect a terminal's `program_resume_records` block method to see the
latest records, their owners, any `untrusted_reason` and the `chosen` record.
The newest trusted report wins, followed by a trusted detected program.
When none qualifies, `chosen` identifies a candidate for review. Only a
record with both `chosen` and `trusted` can launch automatically. The method
can return sensitive command arguments and approved settings in `env`.
The `program_resume_changed` event omits command arguments and
environment data. Raw PTY output can still contain the original report.
Treat stream recordings, session files and API access as sensitive.

On a normal restart rootplex consumes saved launches before trying them.
It starts the approved executable directly in the new PTY, with each
approved argument kept separate, a fresh token and default terminal modes.
It does not run startup files or reconstruct a previous parent shell.
The program should report again after starting. If the launch is rejected
or fails, rootplex falls back to a shell. Restored shells also return to
the primary screen and default input modes. Closing a block discards its
record. A crash or forced kill can lose changes since the last save.

## Programs without OSC 7577

Add `detect = true` to an individual trust rule to opt that program into
foreground detection. Detection is off by default. See
[Antigravity CLI](#antigravity-cli) for its dedicated rule. Use this
only when repeating the original invocation safely restores useful work.

```lua
rootplex.trust{
  name = "notes dashboard",
  path = "/opt/tools/bin/dashboard",
  cwd = "/Users/me/Projects/notes",
  args = { "--profile", "notes" },
  detect = true
}
```

On macOS and Linux the server checks the foreground process's executable,
user, start time, controlling PTY, working directory and argument vector.
The process must be the pane's initial process or a recognized shell's
direct foreground job. An extra argument or a different profile prevents
a match. Only settings explicitly approved in `env` can be captured. Detection
does not infer a command from screen contents, shell history or a title.

A matching record has `source = "detected"`. Explicit reports take priority.
An authenticated withdrawal suppresses detection for that process.
Removing `detect` prevents pending detected launches, even if a reporting
rule would otherwise permit that command. Check `program_resume_records`
to see whether the current foreground process qualifies.

## Sending a resume hint

Programs can check for `OSC7577_TOKEN` in their environment. With session
restoration enabled, each ordinary PTY receives a fresh cryptographically
random token. The server strips
inherited tokens, including client-supplied overrides. Resume is disabled
when running as root, with elevated credentials or with `--restore=false`.

The following Python function belongs **inside the reporting program**.
Pass its current restart argument vector, including the executable, or
pass `None` to withdraw the report. It writes to a terminal on stdout.

```python
import base64
import hashlib
import os
import sys
import time

def report(argv):
    token = os.environ.get("OSC7577_TOKEN")
    if not token or not sys.stdout.isatty():
        return

    def encode(s):
        return base64.b64encode(s.encode("utf-8")).decode("ascii")

    fields = [f"pid={os.getpid()}", f"time={int(time.time())}"]
    if argv is None:
        fields.append("clear=1")
    else:
        fields.append("argv=" + ",".join(map(encode, argv)))
        fields.append("cwd=" + encode(os.getcwd()))
    body = ":".join(fields)
    mac = hashlib.sha256((body + ":" + token).encode("ascii")).hexdigest()
    sys.stdout.write(f"\x1b]7577;{body}:mac={mac}\x1b\\")
    sys.stdout.flush()
```

Never print the token or pass it to a remote machine, a container or a child
with different privileges. It protects against replaying unrelated output.
Other processes with the token can submit authenticated reports. The local
rule remains necessary. No environment variables can be supplied in the
report.

The server verifies the final digest before handling the fields, accepts
timestamps within 60 seconds and ignores a timestamp older than the last
accepted report for that PID. A verified but malformed replacement removes
the owner's stale record. Unknown optional keys are ignored. `need` lists
mandatory keys. The server validates process ancestry, controlling terminal,
user and process start time. It keeps at most eight records per block.
A prompt, terminal reset or alternate screen change cannot withdraw a hint.

## Status and other OSCs

[OSC 7501](https://control-codes.page/proposals/osc-7501/) describes ongoing
work independently of resume. Try this inside a running pane.

```sh
printf '\033]7501;state=working:id=build:app=builder:progress=40\007'
printf '\033]7501;state=done:id=build\007'
printf '\033]7501;state=clear:id=build\007'
```

The `program_status` block method returns current records ordered by ID.
A new report replaces that ID. A child such as `build/tests` inherits an
ancestor's app name. A clear removes the matching subtree. New shell prompts
and process exits clear transient states, retaining completed and failed
results. A full terminal reset clears all statuses. The server keeps 64
records, evicting the least recently updated when full. Clients can follow
`program_status_changed` and `program_status_removed`.

| OSC | Observable behavior |
| --- | --- |
| 0 and 2 | Update the terminal title. |
| 7 | Track the reported working directory for display. Resume uses authenticated data or process information. |
| 9 and 777 | Deliver recognized desktop notifications to connected clients. |
| 9 with subcommand 4 | Send progress reports. |
| 52 | Store clipboard writes on the block for client retrieval. |
| 133 | Observe shell prompt boundaries. |
| 7501 | Record program status and answer capability queries through libghostty-vt. |
| 7577 | Process authenticated resume hints and withdrawals without sending a reply. |
