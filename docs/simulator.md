# Xcode simulator panes

Use a Mac running rootplex with full Xcode selected and an installed iOS
runtime. Simulator support is off by default. Enable it on the Mac hosting
rootplex with `rootplex sim on`.

Both `sim on` and `sim off` refresh existing rootplex-managed guides for
your user and the current project, even if the setting is already correct.
They leave hooks and unmanaged files alone. For other projects, run
`rootplex skill setup --project` there with your usual agent options.
Reload skills in agents that cache them. Hooks that call
`rootplex skill show` pick up the change on their next run.

The preference is per user in `$XDG_CONFIG_HOME/rootplex/simulator`
(normally `~/.config/rootplex/simulator`). No server restart is needed.
Use `rootplex sim status` to check it. Run `rootplex sim off` to hide
the action and disable new simulator commands.
Existing viewers and booted devices keep running.

In rootshell, open the tab's **Run rootplex Action** menu and
choose **Open Xcode Simulator…**. The same action is available to Rex
clients that display configured server actions. Pick the device by name,
iOS version and UDID. The picker goes only to the requesting app.

Start from a terminal in a rootplex session.

```sh
rootplex sim list
rootplex sim open "iPhone Duo" --json
```

The pane opens over the window where you ran the command, even when another
client has activated a different window. Use `-b BLOCK` to target another
pane’s window. Outside a pane, rootplex uses the session’s active window.

Codex can run commands through a shared daemon that inherited another
terminal’s environment. When `CODEX_THREAD_ID` is set, `rootplex whoami --json`
and `sim open` look for a single placed terminal whose chosen, trusted
[resume command](osc.md) matches that thread. Check the top-level
`session_id`, `window_id` and `block_id`. An `inherited_block_id` is diagnostic
only. If reporting is disabled, the thread appears in multiple panes or
lookup fails, `whoami` reports `context_error` and automatic placement stops.
Use `rootplex block ls -s SESSION` and `rootplex capture -s SESSION -b BLOCK --trim`
to verify the conversation, then specify `rootplex sim open -s SESSION -b BLOCK --device UDID`.
An explicit block takes precedence over thread lookup.

The pane floats on the right, occupies 35% of the window width and 90%
of its height, and leaves focus where it was. Use the client's ordinary
controls to move, minimize, dock or close it. Opening the same device in
the same window reuses its pane and restores it if minimized. The default
pane title includes the device name and iOS version. Renaming a pane
does not change which device it matches.
Different devices can run concurrently. Use a UDID when names repeat.
Without a device, open prefers a booted simulator, then an available iPhone.

```sh
rootplex sim open --device "$UDID" --split right --ratio 35
rootplex sim open --device "$UDID" --window --focus
rootplex sim view --device "$UDID"
```

The placement flags apply when creating a pane. The last example runs in
the current terminal. The viewer needs Kitty graphics and SGR pixel mouse
reports. The text-only CLI viewer cannot display simulator frames.
Opening a block starts the viewer asynchronously. Wait for boot before
installing apps. Run device commands on the Mac hosting the simulator.
Only `sim open` goes through the rootplex server.

## Controls

Click or tap the image, drag to swipe, scroll to pan, or type using a US
keyboard layout. Click the bottom row or use these shortcuts.

| Shortcut | Action |
| --- | --- |
| Ctrl-H | Go Home |
| Ctrl-R | Rotate right |
| Ctrl-K | Toggle the software keyboard |
| Ctrl-L | Lock or wake |
| Ctrl-F | Cycle the Duo through partially open, open and closed |
| Ctrl-A | Drag across the bottom row to choose a Duo hinge angle, then release to apply |
| Ctrl-D | Cycle the Duo display through outer, inner and automatic |
| Ctrl-Q | Exit the viewer and leave the device running |

## Automation

Set UDID to a device identifier from `rootplex sim list`. Use an app built
for the iOS Simulator SDK. Tap and swipe coordinates are zero-based pixels
in the full-resolution screenshot, measured from the upper left.

```sh
xcrun simctl bootstatus "$UDID" -b
rootplex sim install --device "$UDID" ./Example.app
rootplex sim launch --device "$UDID" com.example.app
rootplex sim screenshot --device "$UDID" screen.png
rootplex sim tap --device "$UDID" 340 522
rootplex sim type --device "$UDID" "Example"
rootplex sim swipe --device "$UDID" 400 900 400 300
rootplex sim rotate --device "$UDID" left
rootplex sim home --device "$UDID"
```

On Duo, fold while the app is running and verify that its state survives.
The viewer follows the active integrated display. Allow time for the UI
to settle before capturing or sending input. Pin a display with
`--display outer` or `--display inner`. An inactive screen may be black
or show its previous frame. Pinning does not change the physical pose.

```sh
rootplex sim fold --device "$UDID" closed
rootplex sim fold --device "$UDID" partial
rootplex sim fold --device "$UDID" 130
rootplex sim fold --device "$UDID" get
rootplex sim displays --device "$UDID"
rootplex sim screenshot --device "$UDID" --display inner inside.png
rootplex sim fold --device "$UDID" open
```

Closed, partial and open request 0°, 90° and 180°. The command checks
CoreMotion's reported angle. For StandBy, partially fold the device,
show the lock screen and wait for `rootplex sim standby status` to report
hidden. Use `rootplex sim standby 10` to present it for ten seconds and
dismiss it. Add `--device "$UDID"` if more than one device is booted.
Xcode can reject or time out on show or hide during a pose transition.

## How it runs

The server creates a normal terminal block using its own executable.
The viewer boots with simctl, without opening or activating Simulator,
Device Hub or Xcode. Already-running tools can independently respond to
device changes. There is no additional listener, package download or
plugin. Like any terminal, a simulator is visible and controllable by
clients with access to the session.

The macOS bridge reads CoreSimulator IOSurfaces, uses Core Image for
scaling and PNG encoding, and streams changed frames directly over the
terminal connection at up to 12 frames per second. On iOS 27, rootplex
compiles a small embedded Objective-C helper with the selected Xcode
simulator SDK in a temporary directory. It runs in the guest through
simctl spawn and routes gestures to the selected display UUID. Older
runtimes use SimulatorKit input. These private Apple interfaces can change
between Xcode releases. The tested configuration is Xcode 27.3 on Apple
silicon with iOS 27.3.

The terminal approach was inspired by [rex-sim](https://github.com/wobsoriano/rex-sim).
[hinge](https://github.com/artemnovichkov/hinge) and
[serve-sim](https://github.com/EvanBacon/serve-sim) document the simulator
input protocols. None of these projects is installed or invoked at runtime.
