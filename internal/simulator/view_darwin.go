//go:build cgo

package simulator

import (
	"errors"
	"fmt"
	"os"

	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

func (b *bridge) keyEvent(code, direction int) error {
	if b.guestInput() {
		return b.guestEvent(fmt.Sprintf("key %d %d", code, 2-direction))
	}
	return input(1, code, direction, 0, 0, 0)
}

func (b *bridge) sendKey(key string) error {
	code, shift := usage(key)
	if code == 0 {
		return errors.New("use US keyboard characters")
	}
	keys := []int{code}
	if shift {
		keys = []int{225, code}
	}
	return sendChord(keys, b.keyEvent)
}
func (b *bridge) typeText(text string) error {
	for _, r := range text {
		if err := b.sendKey(string(r)); err != nil {
			return err
		}
	}
	return nil
}

func (b *bridge) view() error {
	saved, err := term.MakeRaw(0)
	if err != nil {
		return err
	}
	defer term.Restore(0, saved)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGHUP, syscall.SIGTERM, os.Interrupt)
	defer signal.Stop(stop)
	fmt.Printf("\033]2;%s\007", b.PaneTitle())
	fmt.Print("\033[?1049h\033[?25l\033[?1002h\033[?1006h\033[?1016h")
	defer fmt.Print("\033_Ga=d,d=I,i=1,q=2;\033\\\033[?1016l\033[?1006l\033[?1002l\033[?25h\033[?1049l")
	keys := make(chan event, 128)
	go events(os.Stdin, keys)
	tick := time.NewTicker(time.Second / 12)
	defer tick.Stop()
	var last, held screen
	var rect rectangle
	var cw, ch, edge int
	var x, y float64
	release := func() error {
		if held.idNumber == 0 {
			return nil
		}
		err := b.touch(held, x, y, true, edge)
		held = screen{}
		return err
	}
	defer release()
	var status string
	var expires time.Time
	var previous unix.Winsize
	var misses int
	var poll <-chan error
	var nextRefresh time.Time
	var lastBar string
	var slider, sliding bool
	var degrees int
	for {
		select {
		case <-stop:
			return nil
		case err := <-poll:
			poll = nil
			if err != nil {
				status = "Display unavailable, retrying"
				expires = time.Now().Add(time.Second)
			} else if status == "Display unavailable, retrying" {
				status = ""
			}
		case <-tick.C:
			if b.duo() && b.display == "auto" && poll == nil && time.Now().After(nextRefresh) {
				ch := make(chan error, 1)
				poll = ch
				go func() { ch <- b.refresh() }()
				nextRefresh = time.Now().Add(1500 * time.Millisecond)
			}
			ws, err := unix.IoctlGetWinsize(0, unix.TIOCGWINSZ)
			if err != nil {
				return err
			}
			cols, rows := int(ws.Col), int(ws.Row)
			if cols < 2 || rows < 2 {
				continue
			}
			cw, ch = max(1, int(ws.Xpixel)/cols), max(1, int(ws.Ypixel)/rows)
			if cw == 1 || ch == 1 {
				cw, ch = 9, 18
			}
			s := b.screen()
			if s.idNumber == 0 {
				misses++
				if misses > 120 {
					return errors.New("simulator display disconnected")
				}
				continue
			}
			w, h := size(s)
			next := fit(cols, rows, cw, ch, w, h)
			changed := *ws != previous || next != rect || s.idNumber != last.idNumber || s.orientation != last.orientation
			if changed {
				lastBar = ""
				release()
				fmt.Print("\033_Ga=d,d=I,i=1,q=2;\033\\\033[2J")
			}
			if changed || last != s || s.seed == 0 {
				scale := min(1.0, 720.0/float64(max(w, h)), float64(next.cols*cw)/float64(w), float64(next.rows*ch)/float64(h))
				png, e := capture(s, max(1, int(float64(w)*scale)), max(1, int(float64(h)*scale)))
				if e != nil {
					misses++
					if misses > 120 {
						return e
					}
					continue
				}
				// Report only the first usable display. Rotation and folds
				// subsequently fit inside the existing card.
				if last.idNumber == 0 {
					fmt.Printf("\033]9917;rootplex-simulator;%d;%d\033\\", w, h)
				}
				if _, err = os.Stdout.Write(frame(next, png)); err != nil {
					return err
				}
			}
			misses = 0
			last, rect, previous = s, next, *ws
			if time.Now().After(expires) {
				status = ""
			}
			bar := toolbar(b.duo(), cols)
			if status != "" {
				bar = status
			}
			if slider {
				bar = fmt.Sprintf("0  <--- %3d deg --->  180  ^A cancel", degrees)
			}
			if bar != lastBar {
				fmt.Printf("\033[%d;1H\033[2K\033[7m%s\033[0m", rows, bar[:min(len(bar), cols)])
				lastBar = bar
			}
		case ev, ok := <-keys:
			if !ok || ev.key == "\x11" || ev.key == "\x03" {
				return nil
			}
			if last.idNumber == 0 {
				continue
			}
			onBar := ev.key == "" && (ev.y-1)/ch == int(previous.Row)-1
			if slider {
				if ev.key == "\x01" {
					slider, sliding = false, false
					continue
				}
				if !sliding && onBar && ev.button == 0 && !ev.up {
					sliding = true
				}
				if sliding && ev.key == "" {
					degrees = sliderAngle(ev.x, cw*int(previous.Col))
					if ev.up {
						slider, sliding = false, false
						b.display = "auto"
						if _, e := b.control(strconv.Itoa(degrees)); e != nil {
							status = "Hinge did not confirm angle"
							expires = time.Now().Add(3 * time.Second)
						}
						nextRefresh = time.Time{}
					}
				}
				continue
			}
			if onBar && !ev.up && ev.button == 0 {
				if status != "" {
					status = ""
					continue
				}
				ev.key = toolbarKey(b.duo(), int(previous.Col), (ev.x-1)/cw)
				if ev.key == "" {
					status = ""
					continue
				}
			}
			if ev.key == "\x11" {
				return nil
			}
			expires = time.Now().Add(3 * time.Second)
			status = ""
			var e error
			switch ev.key {
			case "":
				if ev.up {
					e = release()
					break
				}
				u := (float64(ev.x-1)/float64(cw) - float64(rect.x)) / float64(rect.cols)
				v := (float64(ev.y-1)/float64(ch) - float64(rect.y)) / float64(rect.rows)
				if u < 0 || u >= 1 || v < 0 || v >= 1 {
					e = release()
					break
				}
				if ev.button&64 != 0 {
					delta := .19
					if ev.button&1 == 0 {
						delta = -delta
					}
					e = b.swipe(last, u, v, u, max(.01, min(.99, v-delta)))
					break
				}
				if ev.button&3 != 0 {
					continue
				}
				if held.idNumber == 0 {
					held = last
					edge = edgeAt(u, v)
				}
				x, y = u, v
				e = b.touch(held, x, y, false, edge)
			case "\x08":
				e = b.home()
			case "\x0b":
				e = press(2, 0x3f0)
			case "\x0c":
				e = b.lock()
			case "\x12":
				e = b.rotate("right")
			case "\x04":
				if b.duo() {
					b.display = map[string]string{"auto": "outer", "outer": "inner", "inner": "auto"}[b.display]
					status = "Display " + b.display
				}
			case "\x01":
				if b.duo() {
					slider = true
				}
			case "\x06":
				if b.duo() {
					var a string
					a, e = b.control("get")
					if e == nil {
						n := 0.0
						fmt.Sscan(a, &n)
						next := "0"
						if n < 45 {
							next = "90"
						} else if n < 135 {
							next = "180"
						}
						b.display = "auto"
						_, e = b.control(next)
						nextRefresh = time.Time{}
					}
				}
			default:
				e = b.sendKey(ev.key)
			}
			if e != nil {
				status = strings.Map(func(r rune) rune {
					if r < 32 || r > 126 {
						return ' '
					}
					return r
				}, e.Error())
			}
		}
	}
}
