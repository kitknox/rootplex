package cli

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/kitknox/rootplex/internal/transfer"
	"github.com/kitknox/rootplex/internal/wire"
)

const (
	bytesProtocol = wire.ByteStream
	fsCreator     = wire.Files
)

func dataRef(prefix string) string {
	var id [16]byte
	rand.Read(id[:])
	id[6] = id[6]&15 | 0x40
	id[8] = id[8]&63 | 0x80
	return fmt.Sprintf("%s:%x-%x-%x-%x-%x", prefix, id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

// A colon before the first slash separates an optional server label.
func copyPath(arg string) (label, path string, remote bool) {
	if label, path, ok := strings.Cut(arg, ":"); ok && !strings.Contains(label, "/") {
		return label, path, true
	}
	return "", arg, false
}

func (c *client) copyFiles() error {
	if len(c.args) < 2 {
		return errors.New("usage: rootplex cp [-r] SOURCE... DEST")
	}
	last := len(c.args) - 1
	host, dest, toServer := copyPath(c.args[last])
	var paths []string
	for i, arg := range c.args[:last] {
		h, path, remote := copyPath(arg)
		if remote == toServer {
			return errors.New("exactly one side of a copy must be remote")
		}
		if i == 0 && remote {
			host = h
		}
		if remote && !strings.EqualFold(host, h) {
			return errors.New("all sources must be on one host")
		}
		paths = append(paths, path)
	}
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	local, err := transfer.New("fs", M{"working_dir": wd}, nil)
	if err != nil {
		return err
	}
	defer local.Close()
	sid, err := c.session()
	if err != nil {
		return err
	}
	// The control socket must keep responding to pings throughout a copy,
	// including while walking a large directory on the local machine.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer c.conn.Close(websocket.StatusNormalClosure, "")
	call := c.copyControl(ctx)
	created, err := call("session.new_block", M{"session_id": sid, "flavor": fsCreator + ".fs", "options": M{"working_dir": "~"}, "label": "rootplex cp"})
	if err != nil {
		return err
	}
	bid := str(created, "block_id")
	defer call("block.close", M{"session_id": sid, "block_id": bid})
	remote := func(method string, args M) (M, error) {
		return call(fsCreator+"."+method, M{"session_id": sid, "block_id": bid, "args": args})
	}
	recursive := c.on("recursive")
	var stream transfer.Stream
	var reply M
	if toServer {
		var plan M
		plan, stream, err = local.PackLocal(paths, recursive)
		if err == nil {
			reply, err = remote("upload_begin", M{"ref": dataRef("upload"), "path": dest,
				"roots": plan["roots"], "entries": plan["entries"], "size": plan["size"]})
		}
	} else {
		reply, err = remote("download_begin", M{"ref": dataRef("download"), "paths": paths, "recursive": recursive})
		if err == nil {
			stream, err = local.UnpackLocal(paths, recursive, dest, reply)
		}
	}
	if err != nil {
		return err
	}
	ws, err := c.data(str(reply, "ticket"), bytesProtocol)
	if err != nil {
		return err
	}
	defer ws.CloseNow()
	return copyBytes(ws, stream, toServer, c.on("progress"))
}

func (c *client) copyControl(ctx context.Context) func(string, M) (M, error) {
	replies := make(chan M)
	var failure error
	go func() {
		defer close(replies)
		for {
			r, err := c.read(ctx)
			if err != nil {
				failure = err
				return
			}
			if r["type"] == "response" {
				select {
				case replies <- r:
				case <-ctx.Done():
					failure = ctx.Err()
					return
				}
			}
		}
	}()
	read := func(deadline context.Context) (M, error) {
		select {
		case r, ok := <-replies:
			if !ok {
				return nil, failure
			}
			return r, nil
		case <-deadline.Done():
			return nil, deadline.Err()
		}
	}
	return func(method string, args M) (M, error) { return c.callReading(method, args, read) }
}

func copyBytes(ws *websocket.Conn, stream transfer.Stream, toServer, progress bool) error {
	ctx := context.Background()
	var n int64
	last := time.Now()
	note := func(size int) {
		n += int64(size)
		if progress && time.Since(last) > time.Second {
			fmt.Fprintf(os.Stderr, "\r%d archive bytes transferred", n)
			last = time.Now()
		}
	}
	if progress {
		defer func() { fmt.Fprintf(os.Stderr, "\r%d archive bytes transferred\n", n) }()
	}
	finish := func() error {
		for {
			_, buf, err := ws.Read(ctx)
			if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				return nil
			}
			if err != nil {
				return err
			}
			if len(buf) > 0 {
				return errors.New("unexpected bytes after end of stream")
			}
		}
	}
	write := func(buf []byte) error {
		if err := ws.Write(ctx, websocket.MessageBinary, buf); err != nil {
			return err
		}
		note(len(buf))
		return nil
	}
	if toServer {
		result := make(chan error, 1)
		go func() { result <- finish() }()
		if err := stream(nil, write); err != nil {
			return err
		}
		return <-result
	}
	if err := write(nil); err != nil {
		return err
	}
	return stream(func() ([]byte, error) {
		kind, buf, err := ws.Read(ctx)
		if err != nil {
			return nil, err
		}
		if kind != websocket.MessageBinary {
			return nil, errors.New("expected binary data")
		}
		// Hold the end marker until the server confirms that the complete
		// source was sent. Only then may the staged copy become visible.
		if len(buf) == 0 {
			return nil, finish()
		}
		note(len(buf))
		return buf, nil
	}, func([]byte) error { return nil })
}

// useHost tries a named server's configured endpoints in order. If the host
// list records an identity, check it before giving that host any files.
func (c *client) useHost(label string) error {
	list, err := c.call("hosts.list", nil)
	if err != nil {
		return err
	}
	for _, entry := range arr(list["hosts"]) {
		host := obj(entry)
		if !strings.EqualFold(str(host, "label"), label) {
			continue
		}
		var failures []error
		for _, item := range arr(host["endpoints"]) {
			endpoint, _ := item.(string)
			if endpoint == "" {
				continue
			}
			u, parseErr := endpointURL(endpoint)
			if parseErr != nil {
				failures = append(failures, parseErr)
				continue
			}
			endpoint = u.String()
			next := &client{endpoint: endpoint, timeout: c.timeout, options: c.options}
			err = next.connect()
			if id := str(host, "host_id"); err == nil && id != "" {
				var result M
				result, err = next.call("server.status", nil)
				if err == nil && str(result, "host_id") != id {
					err = errors.New("server host_id does not match saved host")
				}
			}
			if err == nil {
				c.conn.CloseNow()
				c.localControl, c.enrollment = next.localControl, nil
				c.clientID, c.revision, c.messageLimit = next.clientID, next.revision, next.messageLimit
				c.conn, c.endpoint, c.events, c.serial = next.conn, endpoint, nil, next.serial
				return nil
			}
			if next.conn != nil {
				next.conn.CloseNow()
			}
			failures = append(failures, err)
		}
		return fmt.Errorf("could not connect to host %q: %v", label, errors.Join(failures...))
	}
	return fmt.Errorf("unknown host %q", label)
}
