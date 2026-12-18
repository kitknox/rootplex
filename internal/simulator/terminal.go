package simulator

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"math"
	"strings"
)

type rectangle struct{ x, y, cols, rows int }

func fit(cols, rows, cw, ch, w, h int) rectangle {
	if cols < 1 || rows < 2 || cw < 1 || ch < 1 || w < 1 || h < 1 {
		return rectangle{}
	}
	scale := min(float64(cols*cw)/float64(w), float64((rows-1)*ch)/float64(h))
	c := max(1, int(math.Round(float64(w)*scale/float64(cw))))
	r := max(1, int(math.Round(float64(h)*scale/float64(ch))))
	return rectangle{(cols - c) / 2, (rows - 1 - r) / 2, c, r}
}
func edgeAt(x, y float64) int {
	switch {
	case y > .97:
		return 3
	case y < .025:
		return 2
	case x < .02:
		return 1
	case x > .98:
		return 4
	}
	return 0
}

// Direct transmission survives remote connections. Replacing the same image
// and placement bounds the terminal's graphics store during long sessions.
func frame(rect rectangle, png []byte) []byte {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "\033[%d;%dH\033_Ga=T,f=100,i=1,p=1,C=1,c=%d,r=%d,q=2,", rect.y+1, rect.x+1, rect.cols, rect.rows)
	for len(png) > 0 {
		n := min(len(png), 3072)
		if n == len(png) {
			buf.WriteString("m=0;")
		} else {
			buf.WriteString("m=1;")
		}
		buf.WriteString(base64.StdEncoding.EncodeToString(png[:n]))
		buf.WriteString("\033\\")
		png = png[n:]
		if len(png) > 0 {
			buf.WriteString("\033_Gq=2,")
		}
	}
	return buf.Bytes()
}

type event struct {
	key          string
	button, x, y int
	up           bool
}

func events(in io.Reader, out chan<- event) {
	defer close(out)
	r := bufio.NewReader(in)
	for {
		ch, _, err := r.ReadRune()
		if err != nil {
			return
		}
		if ch != 27 {
			out <- event{key: string(ch)}
			continue
		}
		if c, _ := r.ReadByte(); c != '[' {
			continue
		}
		var seq strings.Builder
		for seq.Len() < 64 {
			c, err := r.ReadByte()
			if err != nil {
				return
			}
			if c >= 64 && c <= 126 {
				if (c == 'M' || c == 'm') && strings.HasPrefix(seq.String(), "<") {
					e := event{up: c == 'm'}
					if n, _ := fmt.Sscanf(seq.String(), "<%d;%d;%d", &e.button, &e.x, &e.y); n == 3 && e.x > 0 && e.y > 0 {
						out <- e
					}
				} else if seq.Len() == 0 && c >= 'A' && c <= 'D' {
					out <- event{key: "arrow" + string(c)}
				}
				break
			}
			seq.WriteByte(c)
		}
	}
}

func usage(key string) (int, bool) {
	if len(key) == 1 {
		c := key[0]
		if c >= 'a' && c <= 'z' {
			return int(c-'a') + 4, false
		}
		if c >= 'A' && c <= 'Z' {
			return int(c-'A') + 4, true
		}
		for i, row := range []string{"1234567890-=[]\\;'\x60,./", "!@#$%^&*()_+{}|:\"~<>?"} {
			if j := strings.IndexByte(row, c); j >= 0 {
				return []int{30, 31, 32, 33, 34, 35, 36, 37, 38, 39, 45, 46, 47, 48, 49, 51, 52, 53, 54, 55, 56}[j], i == 1
			}
		}
	}
	return map[string]int{" ": 44, "\t": 43, "\r": 40, "\n": 40, "\x7f": 42, "\b": 42, "arrowA": 82, "arrowB": 81, "arrowC": 79, "arrowD": 80}[key], false
}

type tool struct{ label, key string }

func controls(duo bool) []tool {
	tools := []tool{{"Home", "\x08"}, {"Turn", "\x12"}, {"Keys", "\x0b"}, {"Lock", "\x0c"}, {"Quit", "\x11"}}
	if duo {
		tools = append([]tool{{"Fold", "\x06"}, {"Angle", "\x01"}, {"Screen", "\x04"}}, tools...)
	}
	return tools
}
func toolbar(duo bool, cols int) string {
	var bar strings.Builder
	for _, t := range controls(duo) {
		if cols >= 68 {
			bar.WriteString("^" + string(t.key[0]+64) + " ")
		}
		bar.WriteString(t.label + " ")
	}
	return bar.String()
}
func toolbarKey(duo bool, cols, x int) string {
	for _, t := range controls(duo) {
		x -= len(t.label) + 1
		if cols >= 68 {
			x -= 3
		}
		if x < 0 {
			return t.key
		}
	}
	return ""
}

// Inverse of the quarter-turn applied to the native framebuffer.
func nativePoint(orientation int, x, y float64) (float64, float64) {
	switch orientation {
	case 2:
		return 1 - x, 1 - y
	case 3:
		return y, 1 - x
	case 4:
		return 1 - y, x
	}
	return x, y
}

// The slider spans the terminal width. Commit once on release so a drag
// does not queue a new simulator process for each pixel of movement.
func sliderAngle(pixel, width int) int {
	if width < 2 {
		return 0
	}
	return int(math.Round(180 * float64(max(0, min(pixel-1, width-1))) / float64(width-1)))
}
