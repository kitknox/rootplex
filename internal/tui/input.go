package tui

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// Input represents one event. Data is an owned byte slice and is safe to
// retain across reads. Paste chunks keep their complete opening and closing
// markers so the focused application can decide whether to receive them.
type Input struct {
	Data    []byte
	Command string // "prefix", then a single rune or terminal key sequence
	Mouse   *Mouse
	Focus   string // "in" or "out"
	Paste   bool
}

// Mouse uses zero-based cell coordinates. Button is the SGR button number
// without modifier or motion bits (0 left, 1 middle, 2 right, 64/65 wheel).
type Mouse struct {
	X, Y, Button                    int
	Release, Drag, Shift, Alt, Ctrl bool
}

const (
	enterScreen = "\x1b[?1049h\x1b[?25l\x1b[2J\x1b[H\x1b[?1006h\x1b[?1002h\x1b[?1004h\x1b[?2004h"
	leaveScreen = "\x1b[?2026l\x1b[?2004l\x1b[?1004l\x1b[?1002l\x1b[?1006l\x1b[0m\x1b[?25h\x1b[?1049l"
	pasteStart  = "\x1b[200~"
	pasteEnd    = "\x1b[201~"
	mouseStart  = "\x1b[<"
	escapeDelay = 35 * time.Millisecond
)

// TTY owns a private descriptor for the controlling terminal. Polling a
// nonblocking descriptor lets Close interrupt reads and stalled frame writes
// before restoring the terminal, even if the caller's stdin is redirected.
type TTY struct {
	mu       sync.RWMutex
	output   sync.Mutex
	once     sync.Once
	done     chan struct{}
	fd       int
	saved    *unix.Termios
	closeErr error
}

func OpenTTY() (*TTY, error) {
	fd, err := unix.Open("/dev/tty", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, os.NewSyscallError("open /dev/tty", err)
	}
	return openTTY(fd)
}

func openTTY(fd int) (*TTY, error) {
	saved, err := unix.IoctlGetTermios(fd, getTermios)
	if err != nil {
		unix.Close(fd)
		return nil, err
	}
	raw := rawTermios(*saved)
	if err = applyTermios(fd, &raw); err != nil {
		unix.Close(fd)
		return nil, err
	}
	t := &TTY{fd: fd, saved: saved, done: make(chan struct{})}
	if _, err = t.Write([]byte(enterScreen)); err != nil {
		return nil, errors.Join(err, t.Close())
	}
	return t, nil
}

func rawTermios(raw unix.Termios) unix.Termios {
	raw.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON | unix.IXOFF | unix.INPCK
	raw.Oflag &^= unix.OPOST
	raw.Cflag &^= unix.CSIZE | unix.PARENB
	raw.Cflag |= unix.CS8
	raw.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	raw.Cc[unix.VMIN], raw.Cc[unix.VTIME] = 1, 0
	return raw
}

func applyTermios(fd int, attrs *unix.Termios) error {
	for {
		if err := unix.IoctlSetTermios(fd, setTermios, attrs); err != unix.EINTR {
			return err
		}
	}
}

func (t *TTY) Size() (int, int, error) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.fd < 0 {
		return 0, 0, os.ErrClosed
	}
	ws, err := unix.IoctlGetWinsize(t.fd, unix.TIOCGWINSZ)
	if err != nil {
		return 0, 0, err
	}
	return int(ws.Col), int(ws.Row), nil
}

func (t *TTY) Write(b []byte) (int, error) {
	t.output.Lock()
	defer t.output.Unlock()
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.fd < 0 {
		return 0, os.ErrClosed
	}
	return writeTTY(t.fd, b, t.done, 5*time.Second)
}

// Darwin's poll reports /dev/tty as ready even when a read would block.
// Use select for this single descriptor, with a bounded nonblocking retry
// when the process has inherited enough open files to exceed FD_SETSIZE.
func waitTTY(fd int, writing bool, wait time.Duration) (int, error) {
	if fd >= unix.FD_SETSIZE {
		time.Sleep(min(wait, 10*time.Millisecond))
		return 1, nil
	}
	var set unix.FdSet
	set.Set(fd)
	timeout := unix.NsecToTimeval(wait.Nanoseconds())
	if writing {
		return unix.Select(fd+1, nil, &set, nil, &timeout)
	}
	return unix.Select(fd+1, &set, nil, nil, &timeout)
}

func writeTTY(fd int, b []byte, done <-chan struct{}, idle time.Duration) (int, error) {
	total := 0
	deadline := time.Now().Add(idle)
	for total < len(b) {
		select {
		case <-done:
			return total, os.ErrClosed
		default:
		}
		n, err := unix.Write(fd, b[total:])
		if n > 0 {
			total += n
			deadline = time.Now().Add(idle)
		}
		if err == unix.EINTR {
			continue
		}
		if err == unix.EAGAIN {
			if time.Now().After(deadline) {
				return total, os.ErrDeadlineExceeded
			}
			if _, e := waitTTY(fd, true, 40*time.Millisecond); e != nil && e != unix.EINTR {
				return total, e
			}
			continue
		}
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, io.ErrShortWrite
		}
	}
	return total, nil
}

func (t *TTY) Close() error {
	t.once.Do(func() {
		close(t.done)
		t.mu.Lock()
		defer t.mu.Unlock()
		_, screenErr := writeTTY(t.fd, []byte(leaveScreen), nil, 250*time.Millisecond)
		restoreErr := applyTermios(t.fd, t.saved)
		t.closeErr = errors.Join(screenErr, restoreErr, unix.Close(t.fd))
		t.fd = -1
	})
	return t.closeErr
}

func (t *TTY) read(buf []byte, wait time.Duration) (int, error) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.fd < 0 {
		return 0, os.ErrClosed
	}
	n, err := waitTTY(t.fd, false, wait)
	if err != nil || n == 0 {
		return 0, err
	}
	n, err = unix.Read(t.fd, buf)
	if err == unix.EAGAIN {
		return 0, nil
	}
	if n == 0 && err == nil {
		return 0, io.EOF
	}
	return max(n, 0), err
}

// ReadEvents has a single consumer and leaves ownership of events to its
// caller. A bare Escape has a short ambiguity window. A UTF-8 character or
// paste delimiter split between reads waits for its remaining bytes.
func (t *TTY) ReadEvents(ctx context.Context, events chan<- Input) error {
	var p inputParser
	var deadline time.Time
	buf := make([]byte, 16<<10)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		wait := 60 * time.Millisecond
		if !deadline.IsZero() {
			wait = max(0, time.Until(deadline))
		}
		n, err := t.read(buf, wait)
		if err == unix.EINTR || err == unix.EAGAIN {
			continue
		}
		expired := !deadline.IsZero() && !time.Now().Before(deadline)
		if n == 0 && err == nil && !expired {
			continue
		}
		batch := p.feed(buf[:n], err != nil || n == 0)
		deadline = time.Time{}
		if p.waitingEscape() {
			deadline = time.Now().Add(escapeDelay)
		}
		for _, event := range batch {
			select {
			case events <- event:
			case <-ctx.Done():
				return ctx.Err()
			case <-t.done:
				return os.ErrClosed
			}
		}
		if err != nil {
			return err
		}
	}
}

type inputParser struct {
	pending       []byte
	prefix, paste bool
	discardMouse  bool
}

func (p *inputParser) waitingEscape() bool {
	b := p.pending
	if p.paste || bytes.HasPrefix(b, []byte(mouseStart)) {
		return false
	}
	return len(b) > 0 && b[0] == 0x1b && (len(b) == 1 || b[1] == '[' || b[1] == 'O')
}

func (p *inputParser) feed(chunk []byte, flush bool) []Input {
	b := append(p.pending, chunk...)
	p.pending = nil
	var events []Input
	for len(b) > 0 {
		if p.discardMouse || !p.paste && bytes.HasPrefix(b, []byte(mouseStart)) {
			var mouse *Mouse
			b, mouse = p.readMouse(b, flush)
			if mouse != nil {
				events = append(events, Input{Mouse: mouse})
			}
			continue
		}
		if p.paste || bytes.HasPrefix(b, []byte(pasteStart)) {
			p.paste, p.prefix = true, false
			n := len(b)
			if end := bytes.Index(b, []byte(pasteEnd)); end >= 0 {
				n = end + len(pasteEnd)
				p.paste = false
			} else if !flush {
				// Only the possible end marker or unfinished rune is retained.
				for i := min(len(b), len(pasteEnd)-1); i > 0; i-- {
					if bytes.HasSuffix(b, []byte(pasteEnd[:i])) {
						n -= i
						break
					}
				}
				n = completeBytes(b[:n])
			}
			if n == 0 {
				break
			}
			events = append(events, Input{Data: b[:n:n], Paste: true})
			b = b[n:]
			continue
		}
		if b[0] == 2 {
			if p.prefix {
				events = append(events, Input{Data: b[:1:1]})
			} else {
				events = append(events, Input{Command: "prefix"})
			}
			p.prefix = !p.prefix
			b = b[1:]
			continue
		}
		var n int
		if b[0] == 0x1b {
			n = escapeLength(b)
			if n == 0 && flush {
				n = len(b)
			}
			if n == 0 {
				break
			}
			if seq := string(b[:n]); seq == "\x1b[I" || seq == "\x1b[O" {
				focus := "in"
				if seq == "\x1b[O" {
					focus = "out"
				}
				events = append(events, Input{Focus: focus})
				b = b[n:]
				continue
			}
		} else if p.prefix {
			if !flush && !utf8.FullRune(b) {
				break
			}
			_, n = utf8.DecodeRune(b)
		} else {
			n = bytes.IndexAny(b, "\x02\x1b")
			if n < 0 {
				n = len(b)
				if !flush {
					n = completeBytes(b)
				}
			}
			if n == 0 {
				break
			}
		}
		if p.prefix {
			events = append(events, Input{Command: string(b[:n])})
			p.prefix = false
		} else {
			events = append(events, Input{Data: b[:n:n]})
		}
		b = b[n:]
	}
	if len(b) > 0 {
		p.pending = b
	}
	return events
}

// completeBytes allows invalid input through unchanged. It delays only a
// possible partial UTF-8 rune at the end of a read.
func completeBytes(b []byte) int {
	for i := len(b) - 1; i >= 0 && i >= len(b)-utf8.UTFMax; i-- {
		if utf8.RuneStart(b[i]) {
			if !utf8.FullRune(b[i:]) {
				return i
			}
			break
		}
	}
	return len(b)
}

func escapeLength(b []byte) int {
	if len(b) < 2 {
		return 0
	}
	if b[1] != '[' && b[1] != 'O' {
		if !utf8.FullRune(b[1:]) {
			return 0
		}
		_, size := utf8.DecodeRune(b[1:])
		return size + 1
	}
	// CSI and SS3 keys have parameters and a single final byte. Bound the
	// wait on malformed input regardless of how often more bytes arrive.
	for i := 2; i < len(b); i++ {
		if i >= 64 || b[i] < 0x20 || b[i] > 0x7e {
			return i
		}
		if b[i] >= 0x40 {
			return i + 1
		}
	}
	return 0
}

// Keep even malformed SGR reports out of keyboard input. Consume overlong
// parameters across reads without retaining them or losing the next key.
func (p *inputParser) readMouse(b []byte, flush bool) ([]byte, *Mouse) {
	n := len(mouseStart)
	if p.discardMouse {
		n = 0
	}
	for n < len(b) && b[n] >= 0x20 && b[n] < 0x40 {
		n++
	}
	discard := p.discardMouse || n >= 64
	if n == len(b) {
		p.discardMouse = discard && !flush
		if !discard && !flush {
			p.pending = b
		}
		return nil, nil
	}
	p.discardMouse = false
	if b[n] != 'M' && b[n] != 'm' {
		return b[n:], nil
	}
	if discard {
		return b[n+1:], nil
	}
	return b[n+1:], parseMouse(b[len(mouseStart):n], b[n] == 'm')
}

func parseMouse(params []byte, release bool) *Mouse {
	fields := bytes.Split(params, []byte(";"))
	if len(fields) != 3 {
		return nil
	}
	code, e := strconv.ParseUint(string(fields[0]), 10, 8)
	x, ex := strconv.ParseInt(string(fields[1]), 10, 32)
	y, ey := strconv.ParseInt(string(fields[2]), 10, 32)
	if e != nil || ex != nil || ey != nil {
		return nil
	}
	// A drag may leave the terminal. Keep its release so the gesture ends.
	if (x <= 0 || y <= 0) && !release && code&32 == 0 {
		return nil
	}
	return &Mouse{
		X: int(max(x, 1)) - 1, Y: int(max(y, 1)) - 1, Button: int(code) &^ 60,
		Release: release, Drag: code&32 != 0, Shift: code&4 != 0, Alt: code&8 != 0, Ctrl: code&16 != 0,
	}
}
