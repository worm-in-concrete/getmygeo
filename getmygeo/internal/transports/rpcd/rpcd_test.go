package rpcd

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"getmygeo/internal/hash/fnv"
	"getmygeo/internal/protocol/wireframe"
)

func startFakeDaemon(t *testing.T, handler func(req wireframe.Request) wireframe.Response) string {
	t.Helper()
	sockPath := filepath.Join(t.TempDir(), "gmg.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		codec := wireframe.DefaultCodec()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			req, err := codec.DecodeRequest(conn)
			if err == nil {
				resp := handler(req)
				_ = codec.EncodeResponse(conn, resp)
			}
			_ = conn.Close()
		}
	}()

	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
	})
	return sockPath
}

func runServeCapture(t *testing.T, socketPath string, stdinBody string, args ...string) (int, string) {
	t.Helper()
	origIn := os.Stdin
	origOut := os.Stdout

	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(inW, stdinBody); err != nil {
		_ = inR.Close()
		_ = inW.Close()
		t.Fatal(err)
	}
	_ = inW.Close()

	outR, outW, err := os.Pipe()
	if err != nil {
		_ = inR.Close()
		t.Fatal(err)
	}

	os.Stdin = inR
	os.Stdout = outW
	code := Serve(socketPath, args)
	os.Stdin = origIn
	os.Stdout = origOut
	_ = inR.Close()
	_ = outW.Close()

	var buf bytes.Buffer
	_, _ = io.Copy(&buf, outR)
	_ = outR.Close()
	return code, buf.String()
}

func TestToRpcdType(t *testing.T) {
	cases := map[string]string{
		"string":      "String",
		"STRING":      "String",
		"int":         "Integer",
		"uint":        "Integer",
		"int64":       "Integer",
		"uint64":      "Integer",
		"bool":        "Boolean",
		"boolean":     "Boolean",
		"string_list": "Array",
		"int_list":    "Array",
		"array":       "Array",
		"object":      "Object",
		"map":         "Object",
		"float":       "Table",
		"unknown":     "Table",
	}
	for in, want := range cases {
		if got := toRpcdType(in); got != want {
			t.Errorf("toRpcdType(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestServe_BadArgs(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"unknown"},
		{"call"},
	} {
		if code, _ := runServeCapture(t, "/nonexistent.sock", "", args...); code != 1 {
			t.Errorf("Serve(%v) exit = %d, want 1", args, code)
		}
	}
}

func TestServe_ListMethods(t *testing.T) {
	sock := startFakeDaemon(t, func(req wireframe.Request) wireframe.Response {
		if req.Tag != "meta.manifest" {
			return wireframe.Response{OK: false, Error: "unexpected tag"}
		}
		data, _ := json.Marshal(map[string]any{
			"commands": []map[string]any{
				{
					"tag":     "meta.version",
					"payload": []map[string]any{},
				},
				{
					"tag": "list.search",
					"payload": []map[string]any{
						{"json": "query", "type": "string"},
						{"json": "limit", "type": "int"},
						{"json": "regex", "type": "bool"},
						{"json": "lists", "type": "string_list"},
						{"json": "meta", "type": "object"},
						{"json": "extra", "type": "mystery"},
					},
				},
			},
		})
		return wireframe.Response{OK: true, Data: data}
	})

	code, stdout := runServeCapture(t, sock, "", "list")
	if code != 0 {
		t.Fatalf("list exit = %d, want 0", code)
	}
	var got map[string]map[string]string
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("invalid json stdout %q: %v", stdout, err)
	}
	want := map[string]map[string]string{
		"meta.version": {},
		"list.search": {
			"query": "String",
			"limit": "Integer",
			"regex": "Boolean",
			"lists": "Array",
			"meta":  "Object",
			"extra": "Table",
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("list output = %+v, want %+v", got, want)
	}
}

func TestServe_ListErrors(t *testing.T) {
	missingSock := filepath.Join(t.TempDir(), "missing.sock")
	if code, _ := runServeCapture(t, missingSock, "", "list"); code != 2 {
		t.Fatalf("unreachable list exit = %d, want 2", code)
	}

	rejectSock := startFakeDaemon(t, func(req wireframe.Request) wireframe.Response {
		return wireframe.Response{OK: false, Error: "denied"}
	})
	if code, _ := runServeCapture(t, rejectSock, "", "list"); code != 3 {
		t.Fatalf("rejected manifest exit = %d, want 3", code)
	}

	badJSONSock := startFakeDaemon(t, func(req wireframe.Request) wireframe.Response {
		return wireframe.Response{OK: true, Data: json.RawMessage(`{"commands":"not-an-array"}`)}
	})
	if code, _ := runServeCapture(t, badJSONSock, "", "list"); code != 3 {
		t.Fatalf("corrupt manifest exit = %d, want 3", code)
	}
}

func TestServe_CallMethod(t *testing.T) {
	var lastReq wireframe.Request
	sock := startFakeDaemon(t, func(req wireframe.Request) wireframe.Response {
		lastReq = req
		if req.Tag == "list.fail" {
			return wireframe.Response{OK: false, Error: "list missing"}
		}
		return wireframe.Response{OK: true, Data: json.RawMessage(`{"echo":true}`)}
	})

	// Empty stdin normalizes to {}.
	code, stdout := runServeCapture(t, sock, "   ", "call", "meta.version")
	if code != 0 || lastReq.Tag != "meta.version" || string(lastReq.Payload) != "{}" {
		t.Fatalf("empty call code=%d tag=%q payload=%q stdout=%q", code, lastReq.Tag, lastReq.Payload, stdout)
	}

	// String session_id is hashed with fnv.Sum64.
	code, _ = runServeCapture(t, sock, `{"session_id":"abc-123"}`, "call", "event.wait")
	if code != 0 {
		t.Fatalf("string session_id exit = %d, want 0", code)
	}
	var gotPayload map[string]uint64
	if err := json.Unmarshal(lastReq.Payload, &gotPayload); err != nil {
		t.Fatalf("decode forwarded payload: %v", err)
	}
	if want := fnv.Sum64("abc-123"); gotPayload["session_id"] != want {
		t.Fatalf("session_id = %d, want %d", gotPayload["session_id"], want)
	}

	// Numeric session_id passes through unchanged.
	code, _ = runServeCapture(t, sock, `{"session_id":777}`, "call", "event.wait")
	if code != 0 {
		t.Fatalf("numeric session_id exit = %d, want 0", code)
	}
	gotPayload = nil
	if err := json.Unmarshal(lastReq.Payload, &gotPayload); err != nil {
		t.Fatalf("decode numeric payload: %v", err)
	}
	if gotPayload["session_id"] != 777 {
		t.Fatalf("numeric session_id = %d, want 777", gotPayload["session_id"])
	}

	// Business error returns exit code 0 with ok=false JSON.
	code, stdout = runServeCapture(t, sock, `{}`, "call", "list.fail")
	if code != 0 {
		t.Fatalf("business error exit = %d, want 0", code)
	}
	var resp wireframe.Response
	if err := json.Unmarshal([]byte(stdout), &resp); err != nil || resp.OK || resp.Error != "list missing" {
		t.Fatalf("unexpected business error response: %+v err=%v", resp, err)
	}

	// Invalid stdin JSON exits 1; unreachable daemon exits 2.
	if code, _ := runServeCapture(t, sock, `{bad`, "call", "meta.version"); code != 1 {
		t.Fatalf("invalid stdin exit = %d, want 1", code)
	}
	missingSock := filepath.Join(t.TempDir(), "missing.sock")
	if code, _ := runServeCapture(t, missingSock, `{}`, "call", "meta.version"); code != 2 {
		t.Fatalf("unreachable call exit = %d, want 2", code)
	}
}
