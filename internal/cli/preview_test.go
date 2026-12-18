package cli

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestPreviewCLI(t *testing.T) {
	_, socket := startTestServer(t)
	u, err := endpointURL(socket)
	if err != nil {
		t.Fatal(err)
	}
	app := &client{endpoint: u.String(), timeout: 4 * time.Second, options: options{command: "attach"}}
	if err := app.connect(); err != nil {
		t.Fatal(err)
	}
	defer app.conn.CloseNow()
	if _, err := app.call("session.create", M{"label": "preview"}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.call("session.bootstrap", M{"event_scope": "session"}); err != nil {
		t.Fatal(err)
	}
	absolute, _ := filepath.Abs("PLAN.md")
	for _, test := range []struct {
		args           []string
		op, key, value string
	}{
		{[]string{"PLAN.md", "--split", "below"}, "open", "placement", "down"},
		{[]string{"PLAN.md", "--float"}, "open", "placement", "floating"},
		{[]string{"annotations", "--id", "p", "--open", "--json"}, "annotations", "status", "open"},
		{[]string{"reply", "--id", "p", "--comment", "n", "--text", "addressed"}, "reply", "comment", "n"},
		{[]string{"highlight", "--id", "p", "--lines", "2-4"}, "highlight", "lines", "2-4"},
	} {
		done := make(chan error, 1)
		go func() { done <- Run(socket, 4*time.Second, append([]string{"preview", "-s", "preview"}, test.args...)) }()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		for {
			msg, err := app.read(ctx)
			if err != nil {
				cancel()
				select {
				case e := <-done:
					t.Fatal(e)
				default:
					t.Fatal(err)
				}
			}
			event := obj(msg["payload"])
			if event["type"] != "client_perform_requested" {
				continue
			}
			req := obj(event["payload"])
			args := obj(req["args"])
			if req["action"] != "client.preview."+test.op || args[test.key] != test.value || test.op == "open" && args["path"] != absolute {
				t.Errorf("unexpected preview request: %v", req)
			}
			if _, err := app.call("client.reply", M{"call_id": req["call_id"], "result": M{"id": "p"}}); err != nil {
				t.Error(err)
			}
			break
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}

	// An untargeted watch must keep the first pane even after focus changes.
	done := make(chan error, 1)
	go func() {
		done <- Run(socket, 4*time.Second, []string{"preview", "-s", "preview", "annotations", "--watch", "--json"})
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	for pass := 0; pass < 2; {
		msg, err := app.read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		event := obj(msg["payload"])
		if event["type"] != "client_perform_requested" {
			continue
		}
		req := obj(event["payload"])
		id := obj(req["args"])["id"]
		if pass == 0 && id != nil || pass == 1 && id != "p" {
			t.Errorf("watch request %d has id %v", pass, id)
		}
		result := "p"
		if pass == 1 {
			result = "other"
		}
		if _, err := app.call("client.reply", M{"call_id": req["call_id"], "result": M{"id": result}}); err != nil {
			t.Fatal(err)
		}
		pass++
	}
	select {
	case err := <-done:
		if err == nil || err.Error() != "preview watch lost its pane" {
			t.Fatalf("watch redirected: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
