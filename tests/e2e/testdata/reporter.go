// This fixture runs in a real PTY. Its executable name is selected by the
// test to exercise program identity checks without running an installed tool.
package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

func main() {
	token, present := os.LookupEnv("OSC7577_TOKEN")
	args, _ := json.Marshal(os.Args)
	fmt.Printf("token=%t argv=%s\n", present, args)
	if present {
		report := []string{"claude", "--resume", "d2e5ac87-a8d6-42ea-869b-8a18d64bbd08", "--model", "reported"}
		for i, arg := range report {
			report[i] = base64.StdEncoding.EncodeToString([]byte(arg))
		}
		body := fmt.Sprintf("pid=%d:time=%d:argv=%s", os.Getpid(), time.Now().Unix(), strings.Join(report, ","))
		sum := sha256.Sum256([]byte(body + ":" + token))
		fmt.Printf("\x1b]7577;%s:mac=%x\x1b\\", body, sum)
	}
	// Keep the reporting process alive for the server's shutdown checks.
	_, _ = io.Copy(io.Discard, os.Stdin)
}
