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

The pane floats on the right and leaves focus where it was. Rootshell fits
the first display within 60% of the window width and 90% of its height.
Moving or resizing the pane saves your placement. Clients that ignore the
optional layer field `simulator_aspect` (display width divided by height)
use the initial 35% width and 90% height. Use the client's ordinary
controls to move, minimize, dock or close it. Opening the same device with the same initial display selection in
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

## Power

```sh
rootplex sim boot "$UDID"
rootplex sim restart "$UDID"
rootplex sim shutdown "$UDID"
rootplex sim shutdown --all
```

`sim open` and `sim view` boot the device when needed. Use `boot` to start
one without a pane or to wait until it is ready for apps. Closing a pane or
exiting the viewer leaves the device running, so use `shutdown` to stop it.
Without a device, `shutdown` and `restart` require exactly one running
simulator. `--all` stops every iOS simulator on the Mac, including those
started by Xcode or other sessions. Installed apps and data are kept.

An open viewer reconnects after a restart. After a shutdown it exits in
about ten seconds unless the device boots again.

## Automation

Set UDID to a device identifier from `rootplex sim list`. Use an app built
for the iOS Simulator SDK. Tap and swipe coordinates are zero-based pixels
in the full-resolution screenshot, measured from the upper left.

```sh
rootplex sim boot --device "$UDID"
rootplex sim install --device "$UDID" ./Example.app
rootplex sim launch --device "$UDID" com.example.app
rootplex sim screenshot --device "$UDID" screen.png
rootplex sim tap --device "$UDID" 340 522
rootplex sim type --device "$UDID" "Example"
rootplex sim swipe --device "$UDID" 400 900 400 300
rootplex sim rotate --device "$UDID" left
rootplex sim home --device "$UDID"
```

### Inspect and wait

Use a dedicated test device. In the examples below, `sim` always targets
the UDID set above.

```sh
sim() { rootplex sim --device "$UDID" "$@"; }
sim inspect
sim find --label "Sign In"
sim wait --id login --for 8s
sim tap --id login
sim wait --gone --id login
sim wait
sim displays --json
```

`inspect` prints the frontmost app's accessibility tree as JSON. Each
element includes its role, identifier, label and full-resolution pixel
frame. `find` prints an array of exact matches without descendants.
Use either `--id` or `--label`. Tap and long press require exactly one
match and use the center of its frame. Custom views may expose no
elements. Check the screenshot if an element is obscured, clipped or
outside a full-screen app. Accessibility targets the active display.

With a selector, `wait` polls for presence or, with `--gone`, absence.
Without a selector, it waits for 350 ms of unchanged display metadata and
framebuffer seed. Continuous animation may prevent settling. The default
timeout is 10 seconds. A native query in progress can take longer.
On Duo, `displays --json` distinguishes the active panel from the selected
panel. Use `orientation get` for the device pose.

### iPad pointer input

Use a booted iPad simulator with the target app in front. Hover and click
accept screenshot pixels or the center of one exact accessibility match.

```sh
sim hover 400 600 --modifiers shift --duration 2s
sim hover --id timeline-item --modifiers shift
sim click --label "Select" --modifiers command+shift
sim drag 400 600 800 600 --modifiers option --hold 200ms
sim pointer move 400 600
sim screenshot hover.png
sim pointer hide
```

Hover moves a virtual mouse without pressing a button. The default dwell
is one second. Device registration and pointer positioning take extra
time. To inspect a transient effect while Shift is held, run the screenshot
or accessibility check from another terminal during a longer hover.
Check the app's response to verify that the gesture reached the target.

Combine shift, command, option and control with `+`. Modifiers are released
when the gesture finishes. Drag uses touch by default. Pass `--pointer`
or `--modifiers` for a mouse drag. A hover, click or mouse drag disconnects
its virtual devices on completion. `pointer move` leaves an unmodified mouse
connected until `pointer hide`, the next pointer command or a one-minute
timeout. iPadOS can fade the cursor while it is idle.

### Gestures and text

```sh
sim tap 300 900 --count 2
sim longpress --label "Photo" --duration 1s
sim swipe 400 1000 400 300 --duration 250ms
sim drag 300 900 700 900 --hold 600ms --duration 800ms
sim pinch 500 800 100 350
sim twist 500 800 200 -90
sim gesture '[[[100,900],[200,750],[300,900]],[[600,900],[500,750],[400,900]]]'
sim type "café 🐈"
sim key cmd+a
sim key shift+left
sim key return
sim clear
sim paste "Example"
sim hardware-keyboard off
```

Tap supports 1–10 repetitions in one input stream. Long press defaults to
1 second. A swipe takes about 156 ms by default. Drag holds for 500 ms
then moves for 500 ms. Pinch uses start and end radii in pixels. Twist
uses a radius and clockwise degrees. Gesture JSON contains one path per
finger, with equal numbers of [x,y] points, up to 4096 per path. Each
finger visits its points at the same intervals. Use `--duration` for
movement and `--hold` for an optional delay before a custom path.
Each interval setting is limited to one minute. iOS 27 supports up to
five simultaneous fingers. The older SimulatorKit backend accepts two.

`type` sends US keyboard events when possible. Otherwise the entire
string goes through `paste`. Both paste and Unicode input replace the
simulator clipboard, which can sync to the Mac if sharing is enabled.
On iOS 27 paste uses the three-finger spread gesture in an accessible
focused text field. Older runtimes use Cmd+V. App gesture recognizers
and paste restrictions can interfere. Check the result after input.
`clear` sends Cmd+A and Delete. Use `key` with cmd, ctrl, option and
shift modifiers, or named keys such as escape, tab, delete and the arrows.
`keyboard` toggles the on-screen keyboard independently.

### Capture, app lifecycle and diagnostics

```sh
sim screenshot --crop 0,120,900,600 --scale 0.5 detail.png
sim screenshot --points screen.png
sim record --duration 10s session.mp4
sim apps
sim relaunch com.example.app --env DEMO=1 -- -UITesting
sim logs 'process == "Example"'
sim crashes
sim terminate com.example.app
sim uninstall com.example.app
```

Cropping happens in screenshot pixels before resizing. `--points` uses
the device's point scale. `--scale` accepts a positive multiplier up to
4. Input coordinates always use the original screenshot. Record uses
simctl's default display and H.264. Stop recording or streaming logs with
Ctrl+C. Allow recording time for startup and finalization. `crashes` lists
guest reports and Mac diagnostic reports associated with the selected
UDID. Pass a listed filename to print it. Reports and logs can contain
sensitive data. Both launch and relaunch support repeated `--env` and
arguments after `--`. Uninstall removes the app's data.

### Device scenarios

```sh
sim appearance dark
sim contrast enabled
sim content-size extra-large
sim orientation landscapeLeft
sim location set 37.3317,-122.0301
sim location clear
sim privacy grant camera com.example.app
sim privacy reset camera com.example.app
sim push com.example.app notification.apns
sim biometrics enable
sim biometrics success
sim biometrics failure
sim shake
sim memory-warning
```

Omit the value to query appearance, contrast or content size. Use
`xcrun simctl help ui` and `xcrun simctl help privacy` for the installed
runtime's sizes and services. Privacy supports grant, revoke and reset.
Push accepts an APNs JSON file or stdin with `-`. The app must have
notification authorization for alerts. Use `biometrics status`
to inspect enrollment and `biometrics disable` to remove it. Some
operations require a recent Xcode and a compatible booted device.
Device configuration persists between tests.

### Duo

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
simulator SDK and caches it under the user cache directory, keyed by
SDK and helper source. It runs in the guest through
simctl spawn and routes gestures to the selected display UUID. Older
runtimes use SimulatorKit for touch. iPad pointer commands use the guest
helper to register a virtual mouse and, for modifiers, a keyboard. These private Apple interfaces can change
between Xcode releases. The tested configuration is Xcode 27.3 on Apple
silicon with iOS 27.3.

For an opt-in UIKit test, run `ROOTPLEX=/absolute/path/to/rootplex bash
tests/simulator/smoke.sh "$UDID"` on a dedicated booted iPhone 17
simulator with integration enabled. This installs and removes a probe app,
changes the clipboard and verifies received gestures and text through
accessibility. For the pointer test, add `--pointer` after the UDID and
use a dedicated booted iPad Air in portrait. This checks the coordinates
and modifier flags received by UIKit, then removes the probe.

The terminal approach was inspired by [rex-sim](https://github.com/wobsoriano/rex-sim).
[hinge](https://github.com/artemnovichkov/hinge) and
[serve-sim](https://github.com/EvanBacon/serve-sim) document the simulator
input protocols. None of these projects is installed or invoked at runtime.
