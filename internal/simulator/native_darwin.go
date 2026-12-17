package simulator

/*
#cgo LDFLAGS: -framework Foundation -framework CoreImage -framework IOSurface -framework CoreGraphics
#include "native_darwin.h"
*/
import "C"
import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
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
	dir, err := os.MkdirTemp("", "rootplex-sim-")
	if err != nil {
		return err
	}
	b.helper = filepath.Join(dir, "control")
	src := filepath.Join(dir, "control.m")
	if err = os.WriteFile(filepath.Join(dir, "input.h"), inputSource, 0600); err != nil {
		return err
	}
	if err = os.WriteFile(src, controlSource, 0600); err != nil {
		return err
	}
	_, err = run("/usr/bin/xcrun", "--sdk", "iphonesimulator", "clang", "-fobjc-arc", "-mios-simulator-version-min=17.0", "-framework", "Foundation", "-framework", "CoreMotion", src, "-o", b.helper)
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
	if b.guest == nil {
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
		return err
	}
	ack, err := g.out.ReadString('\n')
	if err != nil {
		b.closeInput()
		return fmt.Errorf("simulator input disconnected: %w", err)
	}
	if ack != "ok\n" {
		return errors.New("simulator touchscreen unavailable")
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

// Both integrated displays can be powered while only one hosts the UI.
// Use CoreDevice's active flag even during lock and hinge transitions.
func (b *bridge) refresh() error {
	data, err := b.deviceControl("info", "displays", "-q", "-j", "-")
	if err != nil {
		return err
	}
	var report struct {
		Result struct {
			Displays []struct {
				DisplayID int
				Active    bool
			}
		}
	}
	if err = json.Unmarshal(data, &report); err != nil {
		return err
	}
	for _, panel := range report.Result.Displays {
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
	p := C.captureScreen(s, C.int(w), C.int(h), &n)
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
func (d Device) native(action, display string, args []string) error {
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
	if d.guestInput() && (action == "view" || action == "fold" || action == "lock" || action == "tap" || action == "swipe" || action == "type") {
		defer func() {
			if b.helper != "" {
				os.RemoveAll(filepath.Dir(b.helper))
			}
		}()
		defer b.closeInput()
		if err := b.compile(); err != nil {
			return err
		}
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
	if d.duo() && b.display == "auto" {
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
		for _, id := range []int{1, 3} {
			screen := C.inspectScreen(C.uint(id))
			if screen.idNumber != 0 {
				width, height := size(screen)
				fmt.Printf("%d %s %dx%d selected=%t\n", id, map[int]string{1: "outer", 3: "inner"}[id], width, height, s.idNumber == screen.idNumber)
			}
		}
		return nil
	case "screenshot":
		data, err := capture(s, w, h)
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
	case "type":
		return b.typeText(args[0])
	case "tap", "swipe":
		var coords [4]float64
		for i, arg := range args {
			n, err := strconv.Atoi(arg)
			limit := []int{w, h}[i%2]
			if err != nil || n < 0 || n >= limit {
				return fmt.Errorf("expected pixel coordinates inside %dx%d", w, h)
			}
			coords[i] = (float64(n) + .5) / float64(limit)
		}
		if action == "tap" {
			return b.tap(s, coords[0], coords[1])
		}
		return b.swipe(s, coords[0], coords[1], coords[2], coords[3])
	}
	return errors.New("unknown simulator action")
}

func input(kind, code, dir int, x, y float64, edge int) error {
	return nativeError(C.inputEvent(C.int(kind), C.int(code), C.int(dir), C.double(x), C.double(y), C.int(edge)))
}
func press(kind, code int) error {
	if err := input(kind, code, 1, 0, 0, 0); err != nil {
		return err
	}
	return input(kind, code, 2, 0, 0, 0)
}
func (b *bridge) touch(s C.Screen, x, y float64, up bool, edge int) error {
	x, y = nativePoint(int(s.orientation), x, y)
	if b.guestInput() {
		uuid := C.GoString(&s.uuid[0])
		if uuid == "" {
			return errors.New("missing simulator screen UUID")
		}
		down := 1
		if up {
			down = 0
		}
		return b.guestEvent(fmt.Sprintf("touch %s %.8f %.8f %d", uuid, x, y, down))
	}
	dir := 1
	if up {
		dir = 2
	}
	return input(0, 0x32, dir, x, y, edge)
}
func (b *bridge) tap(s C.Screen, x, y float64) error {
	if err := b.touch(s, x, y, false, 0); err != nil {
		return err
	}
	time.Sleep(55 * time.Millisecond)
	return b.touch(s, x, y, true, 0)
}
func (b *bridge) swipe(s C.Screen, x, y, u, v float64) error {
	edge := edgeAt(x, y)
	for i := 0; i <= 12; i++ {
		t := float64(i) / 12
		if err := b.touch(s, x+(u-x)*t, y+(v-y)*t, false, edge); err != nil {
			b.touch(s, x, y, true, edge)
			return err
		}
		time.Sleep(12 * time.Millisecond)
	}
	return b.touch(s, u, v, true, edge)
}
