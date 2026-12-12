# Using rootplex from a terminal

```sh
rootplex new work
rootplex attach -t work
```

The CLI switches the controlling terminal to its alternate screen.
Press **Ctrl-B**, release it, then press **d** to return to the original
shell. The session and its programs keep running. Attach from any terminal
that can reach the same server.

When running inside a pane, choose a different session. Attaching to the
session that contains the current pane would feed the display back into
itself. To view that session, run `rootplex attach` from another session or
a separate terminal.

`rootplex a work`, `rootplex attach -s work` and
`rootplex attach-session work` select the same session. A session ID works
too. Without a target, the client opens the first session in the list.
Use `rootplex -S /path/to/server.sock attach -r work` to watch without
taking ownership, resizing panes, sending input or modifying the layout.
Read-only mode is a local client preference. The connection itself has
the account's normal permissions.

## Controls

Press **Ctrl-B** before each of these commands.

| Key | Action |
| --- | --- |
| `d` | Detach |
| `?` | Page through help with the arrow keys |
| `Ctrl-B` | Send a literal Ctrl-B |
| `%`, `"` | Split right or below |
| Arrow keys, `o`, `;` | Focus a neighbor, the next pane or the previous focus |
| Ctrl + arrow key | Move a nearby split by one cell |
| `z`, `*` | Toggle zoom or create a floating pane |
| `c` | Create a window |
| `0`–`9`, `n`, `p`, `l` | Select by index, next, previous or last window |
| `w`, `q`, `s` | Choose a window, pane or session |
| `(`, `)` | Switch to the previous or next session |
| `,`, `$` | Rename the current window or session |
| `x`, `&` | Confirm closing a pane or window |
| `u` | Undo a recent closure |
| `[`, `]` | Enter scrollback or paste the last selection |
| `r` | Redraw the display |

When a chooser opens, use the arrows to select and Enter to accept. Escape
cancels. Confirm closures with `y`. In scrollback, use Up, Down, Page Up,
Page Down, `g` or `G`. Space marks a line. Enter copies through the current
line into a buffer held by this attachment. Press `q` or Escape to cancel.
The buffer is discarded on detach.

## Mouse and display

Click a visible pane to focus it, click a window in the status bar to switch
to it and drag a separator to change the split. The wheel scrolls history.
Drag with the left button to highlight text. Releasing the button copies
the selection to this attachment's buffer. Press **Ctrl-B** then **]** to
return to live output and paste. The system clipboard stays unchanged.

History stays in place as output arrives. Press `q` or Escape to return
to live output. Programs that request mouse reporting receive mouse events
at the live screen. Hold Shift to scroll or select locally if the outer
terminal delivers the modified event.

Arrow keys, Home and End follow the focused program's cursor-key mode.
Pasting keeps the literal contents of the paste, even when they include
navigation sequences.

Each visible terminal starts with a native Ghostty snapshot and receives
live output. A normal attachment takes ownership of the visible panes and
fits them to the terminal. The active window, layout and focus are shared
with other clients. When a pane becomes hidden its stream is released.
Switching back requests a new snapshot.

The terminal interface displays text and ANSI styling. It provides a small
set of built-in controls, line-based copying and a one-line chooser.
It does not render inline images or execute configuration files for other
multiplexers. If the control connection closes, run `attach` again.
