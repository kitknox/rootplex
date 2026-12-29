package simulator

/*
#cgo LDFLAGS: -framework Foundation -framework CoreImage -framework IOSurface -framework CoreGraphics
#include "native_darwin.h"
*/
import "C"
import (
	"bufio"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

//go:embed guest/control.m
var controlSource []byte

//go:embed guest/input.h
var inputSource []byte

type screen = C.Screen
type bridge struct {
	Device
	helper  string
	inner   atomic.Bool
	display string
	guest   *guestInput
}

func nativeError(p *C.char) error {
	if p == nil {
		return nil
	}
	return errors.New(C.GoString(p))
}

func (b *bridge) connect() error {
	developer := os.Getenv("DEVELOPER_DIR")
	if developer == "" {
		path, err := run("/usr/bin/xcode-select", "-p")
		if err != nil {
			return err
		}
		developer = strings.TrimSpace(string(path))
	}
	if strings.HasSuffix(developer, ".app") {
		developer = filepath.Join(developer, "Contents", "Developer")
	}
	dir := C.CString(developer)
	id := C.CString(b.UDID)
	defer C.free(unsafe.Pointer(dir))
	defer C.free(unsafe.Pointer(id))
	return nativeError(C.connectDevice(dir, id))
}

// The guest ABI differs from macOS. Build for the selected simulator SDK
// in a private directory and never install a binary into the device.
func (b *bridge) compile() error {
	base, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	sdk, err := run("/usr/bin/xcrun", "--sdk", "iphonesimulator", "--show-sdk-path")
	if err != nil {
		return err
	}
	info, err := os.Stat(strings.TrimSpace(string(sdk)))
	if err != nil {
		return err
	}
	cache := filepath.Join(base, "rootplex", "simulator")
	if err = os.MkdirAll(cache, 0700); err != nil {
		return err
	}
	hash := sha256.New()
	fmt.Fprintf(hash, "%s:%d:%s:%s", sdk, info.ModTime().UnixNano(), controlSource, inputSource)
	b.helper = filepath.Join(cache, fmt.Sprintf("control-%x", hash.Sum(nil)))
	if info, e := os.Lstat(b.helper); e == nil && info.Mode().IsRegular() && info.Mode()&0100 != 0 {
		return nil
	}
	dir, err := os.MkdirTemp(cache, "build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	output := filepath.Join(dir, "control")
	src := filepath.Join(dir, "control.m")
	if err = os.WriteFile(filepath.Join(dir, "input.h"), inputSource, 0600); err != nil {
		return err
	}
	if err = os.WriteFile(src, controlSource, 0600); err != nil {
		return err
	}
	_, err = run("/usr/bin/xcrun", "--sdk", "iphonesimulator", "clang", "-fobjc-arc", "-mios-simulator-version-min=17.0", "-framework", "Foundation", "-framework", "CoreMotion", src, "-o", output)
	if err == nil {
		err = os.Rename(output, b.helper)
	}
	return err
}

// Reuse one simulator-side input stream across a gesture. Closing stdin
// ends the helper, including when the terminal is closed by the server.
type guestInput struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	in     io.WriteCloser
	out    *bufio.Reader
}

func (b *bridge) closeInput() {
	if b.guest == nil {
		return
	}
	g := b.guest
	b.guest = nil
	g.in.Close()
	timer := time.AfterFunc(time.Second, g.cancel)
	g.cmd.Wait()
	timer.Stop()
	g.cancel()
}

func (b *bridge) guestEvent(line string) error {
	reused := b.guest != nil
	if !reused {
		ctx, cancel := context.WithCancel(context.Background())
		cmd := exec.CommandContext(ctx, "/usr/bin/xcrun", "simctl", "spawn", b.UDID, b.helper, "input")
		in, err := cmd.StdinPipe()
		if err != nil {
			cancel()
			return err
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			in.Close()
			cancel()
			return err
		}
		if err = cmd.Start(); err != nil {
			cancel()
			return err
		}
		b.guest = &guestInput{cmd, cancel, in, bufio.NewReader(out)}
	}
	g := b.guest
	timer := time.AfterFunc(5*time.Second, g.cancel)
	defer timer.Stop()
	if _, err := fmt.Fprintln(g.in, line); err != nil {
		b.closeInput()
		// A device restart ends the helper. Nothing was delivered, so it is
		// safe to send the event again through a new one.
		if reused {
			return b.guestEvent(line)
		}
		return err
	}
	ack, err := g.out.ReadString('\n')
	if err != nil {
		b.closeInput()
		return fmt.Errorf("simulator input disconnected: %w", err)
	}
	if ack != "ok\n" {
		return errors.New("simulator input unavailable")
	}
	return nil
}

func (b *bridge) home() error {
	_, err := simctl("launch", b.UDID, "com.apple.springboard")
	return err
}

func (b *bridge) control(arg string) (string, error) {
	out, err := simctl("spawn", b.UDID, b.helper, arg)
	return strings.TrimSpace(string(out)), err
}

type displayInfo struct {
	DisplayID  int
	Active     bool
	PointScale float64
}

func (b *bridge) displayInfo() ([]displayInfo, error) {
	data, err := b.deviceControl("info", "displays", "-q", "-j", "-")
	if err != nil {
		return nil, err
	}
	var report struct {
		Result struct{ Displays []displayInfo }
	}
	if err = json.Unmarshal(data, &report); err != nil {
		return nil, err
	}
	return report.Result.Displays, nil
}

// Both integrated displays can be powered while only one hosts the UI.
// Use CoreDevice's active flag even during lock and hinge transitions.
func (b *bridge) refresh() error {
	panels, err := b.displayInfo()
	if err != nil {
		return err
	}
	for _, panel := range panels {
		if panel.Active && (panel.DisplayID == 1 || panel.DisplayID == 3) {
			b.inner.Store(panel.DisplayID == 3)
			return nil
		}
	}
	return errors.New("no active Duo screen, try --display outer or inner")
}
func (b *bridge) deviceControl(group, action string, args ...string) ([]byte, error) {
	return run("/usr/bin/xcrun", append([]string{"devicectl", "device", group, action, "-d", b.UDID}, args...)...)
}
func (b *bridge) standby(arg string) error {
	var data []byte
	var err error
	switch arg {
	case "status":
		data, err = b.deviceControl("info", "standby")
	case "show", "hide":
		data, err = b.deviceControl("settings", "standby", "--"+arg)
	default:
		seconds, e := strconv.Atoi(arg)
		if e != nil || seconds < 1 || seconds > 90 {
			return errors.New("standby expects show, hide, status or 1–90 seconds")
		}
		data, err = b.deviceControl("settings", "standby", "--show", "--duration", arg)
	}
	if err == nil {
		fmt.Print(string(data))
	}
	return err
}
func (b *bridge) screen() C.Screen {
	id := 1
	if b.display == "inner" || b.display == "auto" && b.inner.Load() {
		id = 3
	}
	return C.inspectScreen(C.uint(id))
}
func size(s C.Screen) (int, int) {
	if s.orientation == 3 || s.orientation == 4 {
		return int(s.height), int(s.width)
	}
	return int(s.width), int(s.height)
}
func capture(s C.Screen, w, h int) ([]byte, error) {
	var n C.size_t
	p := C.captureScreen(s, C.int(w), C.int(h), &n, 0, 0, 0, 0)
	if p == nil {
		return nil, errors.New("simulator framebuffer unavailable")
	}
	defer C.free(p)
	return C.GoBytes(p, C.int(n)), nil
}
func (b *bridge) lock() error {
	if b.guestInput() {
		_, err := b.control("lock")
		return err
	}
	return press(2, 1)
}
func (b *bridge) fold(arg string) error {
	if !b.duo() {
		return errors.New("fold requires an iPhone Duo")
	}
	a, err := angle(arg)
	if err != nil {
		return err
	}
	result, err := b.control(a)
	if err == nil {
		fmt.Println(result)
	}
	return err
}
func (b *bridge) rotate(direction string) error {
	if direction != "left" && direction != "right" {
		return errors.New("rotate expects left or right")
	}
	_, err := b.deviceControl("orientation", "rotate", direction)
	return err
}
func (d Device) native(r Request) error {
	action, display, args := r.Action, r.Display, r.Args
	b := &bridge{Device: d, display: display}
	if display == "" {
		b.display = "auto"
	}
	if action == "rotate" {
		return b.rotate(args[0])
	}
	if action == "standby" {
		return b.standby(args[0])
	}
	if action == "home" {
		return b.home()
	}
	needsHelper := r.pointerInput()
	if needsHelper && !strings.Contains(d.Type, "iPad") {
		return errors.New("pointer input requires an iPad simulator")
	}
	switch action {
	case "view", "fold", "lock", "longpress", "tap", "drag", "pinch", "twist", "gesture", "swipe", "key", "type", "paste", "clear":
		needsHelper = needsHelper || d.guestInput()
	}
	if needsHelper {
		defer b.closeInput()
		if err := b.compile(); err != nil {
			return err
		}
	}
	if action == "pointer" {
		if args[0] == "hide" {
			_, err := simctl("spawn", b.UDID, b.helper, "hide")
			return err
		}
		r.Args = args[1:]
	}
	if action == "lock" && d.guestInput() {
		return b.lock()
	}
	if action == "fold" && len(args) == 1 {
		return b.fold(args[0])
	}
	if err := b.connect(); err != nil {
		return err
	}
	switch action {
	case "memory-warning":
		return nativeError(C.configureDevice(-1))
	case "hardware-keyboard":
		if args[0] != "on" && args[0] != "off" {
			return errors.New("expected on or off")
		}
		return nativeError(C.configureDevice(map[string]C.int{"on": 1}[args[0]]))
	case "type", "key", "clear", "paste":
		return b.textInput(r)
	case "wait":
		return b.wait(r)
	}
	if d.duo() && (b.display == "auto" || action == "displays" || action == "inspect" || r.selector()) {
		// A fold can temporarily leave both screens inactive.
		for i := 0; ; i++ {
			err := b.refresh()
			if err == nil {
				break
			}
			if i == 3 {
				return err
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
	if action == "view" {
		return b.view()
	}
	s := b.screen()
	if s.idNumber == 0 {
		return errors.New("no simulator display, check that the device has finished booting")
	}
	w, h := size(s)
	switch action {
	case "displays":
		return b.displays(s, r)
	case "inspect", "find":
		return b.inspect(s, r)
	case "screenshot":
		data, err := b.screenshot(s, r)
		if err != nil {
			return err
		}
		if len(args) == 0 || args[0] == "-" {
			_, err = os.Stdout.Write(data)
			return err
		}
		return os.WriteFile(args[0], data, 0600)

	case "lock":
		return b.lock()
	case "keyboard":
		return press(2, 0x3f0)
	case "pointer", "hover", "click", "tap", "longpress", "drag", "pinch", "twist", "gesture", "swipe":
		if r.selector() {
			matches, err := b.matches(s, r)
			if err != nil {
				return err
			}
			if len(matches) != 1 {
				return fmt.Errorf("expected exactly one element, found %d", len(matches))
			}
			m := matches[0]
			if m.Width <= 0 || m.Height <= 0 {
				return errors.New("element has no tappable frame")
			}
			r.Args = []string{strconv.Itoa(m.X + m.Width/2), strconv.Itoa(m.Y + m.Height/2)}
		}
		g, err := r.plan(w, h)
		if err != nil {
			return err
		}
		if r.pointerInput() {
			return b.pointerGesture(r, g)
		}
		return b.play(s, g)
	}
	return errors.New("unknown simulator action")
}

func (b *bridge) play(s screen, g gesture) error {
	if !b.guestInput() && len(g.frames[0]) > 2 {
		return errors.New("more than two fingers requires iOS 27")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	edge := 0
	if len(g.frames) > 1 {
		first := g.frames[0][0]
		edge = edgeAt(first.x, first.y)
	}
	return g.play(ctx, func(f touchFrame, up bool) error { return b.contacts(s, f, up, edge) })
}

func input(kind, code, dir int, x, y float64, edge int) error {
	return nativeError(C.inputEvent(C.int(kind), C.int(code), C.int(dir), C.double(x), C.double(y), C.int(edge), -1, -1))
}
func press(kind, code int) error {
	if err := input(kind, code, 1, 0, 0, 0); err != nil {
		return err
	}
	return input(kind, code, 2, 0, 0, 0)
}
func (b *bridge) touch(s C.Screen, x, y float64, up bool, edge int) error {
	return b.contacts(s, touchFrame{{x, y}}, up, edge)
}
func (b *bridge) contacts(s screen, f touchFrame, up bool, edge int) error {
	dir := 1
	if up {
		dir = 2
	}
	if b.guestInput() {
		uuid := C.GoString(&s.uuid[0])
		if uuid == "" {
			return errors.New("missing simulator screen UUID")
		}
		var line strings.Builder
		fmt.Fprintf(&line, "touch %s %d", uuid, 2-dir)
		for _, p := range f {
			x, y := nativePoint(int(s.orientation), p.x, p.y)
			fmt.Fprintf(&line, " %.8f %.8f", x, y)
		}
		return b.guestEvent(line.String())
	}
	x, y := nativePoint(int(s.orientation), f[0].x, f[0].y)
	u, v := -1., -1.
	if len(f) > 1 {
		u, v = nativePoint(int(s.orientation), f[1].x, f[1].y)
	}
	return nativeError(C.inputEvent(0, 0x32, C.int(dir), C.double(x), C.double(y), C.int(edge), C.double(u), C.double(v)))
}
func (b *bridge) swipe(s C.Screen, x, y, u, v float64) error {
	g := gesture{count: 1, travel: 156 * time.Millisecond}
	for i := 0; i <= 12; i++ {
		t := float64(i) / 12
		g.frames = append(g.frames, touchFrame{{x + (u-x)*t, y + (v-y)*t}})
	}
	return b.play(s, g)
}

func (b *bridge) pointerGesture(r Request, g gesture) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	err := r.playPointer(ctx, g, b.guestEvent)
	if err == nil && r.Action == "pointer" {
		// The guest owns the unmodified pointer until hide or the one-minute timeout.
		guest := b.guest
		b.guest = nil
		guest.in.Close()
		go func() { guest.cmd.Wait(); guest.cancel() }()
	}
	return err
}
