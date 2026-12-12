//go:build tmux

package tmux

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Protocol 8 uses native-endian imsg records on a local stream socket.
const (
	nativeProtocol = 8
	nativeHeader   = 16
	nativeMax      = 16384

	flagReadOnly       = 0x800
	flagControl        = 0x2000
	flagControlControl = 0x4000

	msgVersion     = 12
	msgFlags       = 100
	msgTerm        = 101
	msgTTY         = 102
	msgStdin       = 104
	msgEnviron     = 105
	msgIdentified  = 106
	msgPID         = 107
	msgCwd         = 108
	msgFeatures    = 109
	msgStdout      = 110
	msgLongFlags   = 111
	msgTerminfo    = 112
	msgCommand     = 200
	msgDetach      = 201
	msgExit        = 203
	msgExited      = 204
	msgExiting     = 205
	msgReady       = 207
	msgResize      = 208
	msgShell       = 209
	msgShutdown    = 210
	msgWakeup      = 216
	msgClientFlags = 218
	msgWriteOpen   = 303
	msgWrite       = 304
	msgWriteReady  = 305
)

var nativeOrder = binary.NativeEndian

type nativeWire struct {
	conn       *net.UnixConn
	input      *bufio.Reader
	rights     []int
	legacy     bool
	identified bool
	oob        []byte
	files      []nativeFile
}

type nativeFile struct {
	file            *os.File
	restoreBlocking bool
}

// SCM_RIGHTS can accompany a read containing several records. Consume the
// descriptors in order only when the corresponding marked record is parsed.
func (w *nativeWire) Read(p []byte) (int, error) {
	n, size, flags, _, err := w.conn.ReadMsgUnix(p, w.oob)
	if err != nil {
		return 0, err
	}
	if size > 0 {
		msgs, err := unix.ParseSocketControlMessage(w.oob[:size])
		if err != nil {
			return 0, err
		}
		for _, msg := range msgs {
			if msg.Header.Level != unix.SOL_SOCKET || msg.Header.Type != unix.SCM_RIGHTS {
				continue
			}
			fds, err := unix.ParseUnixRights(&msg)
			if err != nil {
				return 0, err
			}
			w.rights = append(w.rights, fds...)
		}
	}
	if flags&unix.MSG_CTRUNC != 0 || len(w.rights) > 2 || w.identified && len(w.rights) != 0 {
		return 0, errors.New("invalid client descriptor list")
	}
	if n == 0 {
		return 0, io.EOF
	}
	return n, nil
}

func (w *nativeWire) close() {
	w.conn.Close()
	w.closeFiles()
	for _, fd := range w.rights {
		unix.Close(fd)
	}
}

func (w *nativeWire) closeFiles() {
	for _, f := range w.files {
		if f.restoreBlocking {
			f.file.SetDeadline(time.Now())
			unix.SetNonblock(int(f.file.Fd()), false)
		}
		f.file.Close()
	}
	w.files = nil
}

func (w *nativeWire) takeFile(poll bool) (*os.File, error) {
	fd := w.rights[0]
	restore := false
	if poll {
		// A control pipe must be pollable so cancellation can interrupt
		// reads. Its file status flags are shared with the sender.
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
		if err != nil {
			return nil, err
		}
		if flags&unix.O_NONBLOCK == 0 {
			if err = unix.SetNonblock(fd, true); err != nil {
				return nil, err
			}
			restore = true
		}
	}
	f := os.NewFile(uintptr(fd), "tmux-client")
	w.files = append(w.files, nativeFile{f, restore})
	w.rights = w.rights[1:]
	return f, nil
}

func (w *nativeWire) receive() (uint32, []byte, error) {
	var h [nativeHeader]byte
	if _, err := io.ReadFull(w.input, h[:]); err != nil {
		return 0, nil, err
	}
	kind, length := nativeOrder.Uint32(h[:]), nativeOrder.Uint32(h[4:])
	// Legacy imsg has a 16-bit size and separate flags. Newer revisions
	// encode descriptor presence in the high bit of a 32-bit size.
	marked := length&0x80000000 != 0
	length &= 0x7fffffff
	if length > nativeMax && !marked {
		flags := nativeOrder.Uint16(h[6:])
		if flags > 1 {
			return 0, nil, errors.New("invalid imsg flags")
		}
		if !w.identified {
			w.legacy = true
		}
		length = uint32(nativeOrder.Uint16(h[4:]))
		marked = flags == 1
	}
	if length < nativeHeader || length > nativeMax {
		return 0, nil, errors.New("invalid imsg frame size")
	}
	if nativeOrder.Uint32(h[8:])&0xff != nativeProtocol {
		w.send(msgVersion, nil)
		return 0, nil, errors.New("incompatible tmux client protocol")
	}
	if marked != (kind == msgStdin || kind == msgStdout) || marked && (len(w.rights) == 0 || length != nativeHeader) {
		return 0, nil, errors.New("unexpected tmux descriptor marker")
	}
	body := make([]byte, length-nativeHeader)
	_, err := io.ReadFull(w.input, body)
	return kind, body, err
}

func (w *nativeWire) send(kind uint32, body []byte) error {
	if len(body) > nativeMax-nativeHeader {
		return errors.New("tmux reply exceeds the record size")
	}
	frame := make([]byte, nativeHeader+len(body))
	nativeOrder.PutUint32(frame, kind)
	if w.legacy {
		nativeOrder.PutUint16(frame[4:], uint16(len(frame)))
	} else {
		nativeOrder.PutUint32(frame[4:], uint32(len(frame)))
	}
	nativeOrder.PutUint32(frame[8:], nativeProtocol)
	nativeOrder.PutUint32(frame[12:], uint32(os.Getpid()))
	copy(frame[nativeHeader:], body)
	if err := w.conn.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	_, err := w.conn.Write(frame)
	return err
}

func nativeArgs(body []byte) ([]string, error) {
	if len(body) < 4 {
		return nil, errors.New("missing tmux argument count")
	}
	count := nativeOrder.Uint32(body)
	body = body[4:]
	if count > uint32(len(body)) || bytes.Count(body, []byte{0}) != int(count) || (len(body) != 0 && body[len(body)-1] != 0) {
		return nil, errors.New("invalid tmux argument vector")
	}
	if count == 0 {
		return nil, nil
	}
	return strings.Split(string(body[:len(body)-1]), "\x00"), nil
}

func (c *Client) identify() error {
	var flags uint64
	// Resolve aliases in the same order as the direct CLI, independently
	// of the order in which the launcher supplied environment records.
	var block, session [3]string
	// Keep the negotiation bounded even if a peer sends endless environment
	// entries. Only the two identifiers needed to detect recursion survive.
	for total := 0; total < 8<<20; {
		kind, body, err := c.wire.receive()
		if err != nil {
			return err
		}
		total += nativeHeader + len(body)
		if c.wire.identified {
			if kind == msgShell {
				return errors.New("the shell launcher is unavailable on this socket")
			}
			if kind != msgCommand {
				return errors.New("expected a tmux command")
			}
			c.Args, err = nativeArgs(body)
			return err
		}
		if (kind == msgFlags || kind == msgLongFlags) && len(c.wire.files) != 0 {
			return errors.New("client flags arrived after input descriptors")
		}
		switch kind {
		case msgFlags, msgFeatures, msgPID:
			if len(body) != 4 {
				return errors.New("invalid client metadata")
			}
			if kind == msgFlags {
				flags |= uint64(nativeOrder.Uint32(body))
			}
			if kind == msgPID {
				c.PID = int(nativeOrder.Uint32(body))
			}
		case msgLongFlags:
			if len(body) != 8 {
				return errors.New("invalid client flags")
			}
			flags |= nativeOrder.Uint64(body)
		case msgTerm, msgTerminfo, msgTTY, msgCwd, msgEnviron:
			if len(body) == 0 || body[len(body)-1] != 0 || bytes.IndexByte(body[:len(body)-1], 0) >= 0 {
				return errors.New("invalid client metadata string")
			}
			value := string(body[:len(body)-1])
			switch kind {
			case msgTerm:
				c.Term = value
			case msgTTY:
				c.TTYName = value
			case msgCwd:
				c.Cwd = value
			case msgEnviron:
				key, id, ok := strings.Cut(value, "=")
				if ok && id != "" {
					switch key {
					case "ROOTPLEX_BLOCK_ID":
						block[0] = id
					case "REX_BLOCK_ID":
						block[1] = id
					case "REX_BLOCK":
						block[2] = id
					case "ROOTPLEX_SESSION_ID":
						session[0] = id
					case "REX_SESSION_ID":
						session[1] = id
					case "REX_SESSION":
						session[2] = id
					}
				}
			}
		case msgStdin, msgStdout:
			dest := &c.Input
			if kind == msgStdout {
				dest = &c.Output
			}
			if *dest != nil {
				return errors.New("duplicate client descriptor")
			}
			*dest, err = c.wire.takeFile(flags&flagControl != 0 && (kind == msgStdin || flags&flagControlControl == 0))
			if err != nil {
				return err
			}
		case msgIdentified:
			if len(body) != 0 || c.Input == nil || c.Output == nil || len(c.wire.rights) != 0 {
				return errors.New("incomplete client identification")
			}
			if id := cmp.Or(block[:]...); id != "" {
				c.Host["block_id"] = id
			}
			if id := cmp.Or(session[:]...); id != "" {
				c.Host["session_id"] = id
			}
			c.ReadOnly = flags&flagReadOnly != 0
			c.identifyFlags = flags
			c.Control = flags&flagControl != 0
			c.ControlControl = flags&flagControlControl != 0
			if c.ControlControl {
				if !c.Control {
					return errors.New("invalid control mode")
				}
				c.Output = c.Input
			}
			c.wire.identified = true
		default:
			return fmt.Errorf("unexpected tmux identification record %d", kind)
		}
	}
	return errors.New("tmux identification limit exceeded")
}
