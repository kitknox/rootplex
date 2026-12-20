//go:build tmux

package tui

import (
	"context"
	"errors"
	"os"
	"time"

	ws "github.com/coder/websocket"
	"golang.org/x/sys/unix"
)

type ClientTerminal struct {
	Input    *os.File
	Resize   <-chan os.Signal
	Ready    func() error
	Activity func()
	Switches <-chan SessionChange
	Joined   func(string, string)
}

// Run attaches a terminal passed by a local client. Never reopen a client
// supplied pathname. A duplicate shares its file status flags with the sender.
func (client ClientTerminal) Run(ctx context.Context, control *ws.Conn, sid string, timeout time.Duration, readOnly bool, dial dialFunc, host M, revision int) error {
	if client.Input == nil {
		return errors.New("attach requires a terminal")
	}
	fd := int(client.Input.Fd())
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil {
		return err
	}
	defer unix.FcntlInt(uintptr(fd), unix.F_SETFL, flags)
	open := func() (*TTY, error) {
		dupe, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
		if err != nil {
			return nil, err
		}
		if err = unix.SetNonblock(dupe, true); err != nil {
			unix.Close(dupe)
			return nil, err
		}
		tty, err := openTTY(dupe)
		if err != nil {
			return nil, err
		}
		if err = client.Ready(); err != nil {
			tty.Close()
			return nil, err
		}
		return tty, nil
	}
	return runUI(ctx, control, sid, timeout, readOnly, dial, host, revision, terminalEvents{
		openTerminal: open, resize: client.Resize, switches: client.Switches,
		joined: client.Joined, activity: client.Activity,
	})
}

type Peer struct{ *channel }

func SessionGone(err error) bool { return errors.Is(err, errDetach) }

// RawControl leaves the primary screen intact. Pipes need no line discipline.
func RawControl(input *os.File) (func(), error) {
	fd := int(input.Fd())
	saved, err := unix.IoctlGetTermios(fd, getTermios)
	if errors.Is(err, unix.ENOTTY) {
		return func() {}, nil
	}
	if err != nil {
		return nil, err
	}
	raw := rawTermios(*saved)
	raw.Iflag |= unix.ICRNL
	raw.Oflag |= unix.OPOST | unix.ONLCR
	if err = applyTermios(fd, &raw); err != nil {
		return nil, err
	}
	return func() { applyTermios(fd, saved) }, nil
}

func NewPeer(ctx context.Context, conn *ws.Conn, dial dialFunc, timeout time.Duration) *Peer {
	return &Peer{newChannel(ctx, conn, dial, timeout)}
}
func (p *Peer) Call(method string, args M) (M, error) { return p.call(method, args) }
func (p *Peer) Open(sid, bid string) (*ws.Conn, func([]byte, func([]byte) error, func(M) error) error, error) {
	conn, nonce, err := p.open(sid, bid)
	parser := newParser(nonce)
	return conn, parser.feed, err
}
func (p *Peer) Done() <-chan struct{}    { return p.ended }
func (p *Peer) Changed() <-chan struct{} { return p.changed }
func (p *Peer) Close()                   { p.ctrl.CloseNow() }
