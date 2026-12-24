package socket

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"getmygeo/internal/cli"
	"getmygeo/internal/getmygeo/access"
	"getmygeo/internal/protocol/wireframe"
)

func TestServer_RpcdTransportBlocksAdminAndInternal(t *testing.T) {
	dir := t.TempDir()
	rpcdPath := filepath.Join(dir, "rpcd.sock")

	pnl := wireframe.NewPanel(access.New())
	wireframe.Register[struct{}](pnl, "test.read", wireframe.Spec{
		Access: wireframe.AccessRead,
	}, nil, func(context.Context, wireframe.Caller, struct{}) wireframe.Response {
		return wireframe.NewData(map[string]string{"ok": "yes"})
	})
	wireframe.Register[struct{}](pnl, "test.admin", wireframe.Spec{
		Access: wireframe.AccessAdmin,
	}, nil, func(context.Context, wireframe.Caller, struct{}) wireframe.Response {
		return wireframe.NewData(map[string]string{"ok": "admin"})
	})
	wireframe.Register[struct{}](pnl, "test.internal", wireframe.Spec{
		Access: wireframe.AccessInternal,
	}, nil, func(context.Context, wireframe.Caller, struct{}) wireframe.Response {
		return wireframe.NewData(map[string]string{"ok": "internal"})
	})

	ln := NewListener(ListenerConfig{Path: rpcdPath, Mode: 0660})
	if err := ln.Open(); err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer ln.Close()

	srv := NewServer(ln, ServerOptions{
		Transport: wireframe.Transport("rpcd"),
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ctx, pnl)
	}()

	client := cli.New(rpcdPath, nil)
	callCtx, callCancel := context.WithTimeout(ctx, 5*time.Second)
	defer callCancel()

	// Read succeeds on rpcd socket.
	resp, err := client.Call(callCtx, wireframe.Request{Tag: "test.read"})
	if err != nil || !resp.OK {
		t.Fatalf("test.read = (%+v, %v), want OK=true", resp, err)
	}

	// Admin MUST be denied on rpcd socket even when peer is same process / root.
	resp, err = client.Call(callCtx, wireframe.Request{Tag: "test.admin"})
	if err != nil {
		t.Fatalf("test.admin transport err = %v", err)
	}
	if resp.OK {
		t.Fatalf("test.admin unexpectedly allowed on rpcd socket")
	}

	// Internal MUST be denied on rpcd socket.
	resp, err = client.Call(callCtx, wireframe.Request{Tag: "test.internal"})
	if err != nil {
		t.Fatalf("test.internal transport err = %v", err)
	}
	if resp.OK {
		t.Fatalf("test.internal unexpectedly allowed on rpcd socket")
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Serve err = %v", err)
	}
}
