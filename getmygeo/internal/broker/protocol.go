// Package broker implements privilege separation between the root broker
// process and the unprivileged getmygeo worker daemon, plus debounced
// post-update hook execution driven solely by trusted UCI configuration.
package broker

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"getmygeo/internal/uci"
)

// MaxFrameSize bounds a single IPC line exchanged between child and broker.
const MaxFrameSize = 64 * 1024

// MaxActiveRuns caps the number of in-flight update descriptors accepted in
// one OpHookSync message.
const MaxActiveRuns = 64

// IPC operations supported over the broker/child socketpair.
const (
	OpPing               = "ping"
	OpHookTrigger        = "hook.trigger"
	OpHookSync           = "hook.sync"
	OpReload             = "reload"
	OpConfigMutate       = "config.mutate"
	OpOpenRoot           = "sandbox.open_root"
	OpCheckFileInUse     = "sandbox.check_in_use"
	OpEnsureConfigAccess = "config.ensure_access"
)

// ActiveRun identifies one in-flight list update used by the broker to hold
// matching debounced hooks until a batch finishes.
type ActiveRun struct {
	List  string `json:"list"`
	Group string `json:"group,omitempty"`
}

// Request is sent by the unprivileged child daemon to the root broker.
// It intentionally cannot carry shell commands, script paths, service names,
// or raw UCI text: the broker resolves hooks exclusively from its own trusted
// UCI config and only accepts narrow, schema-validated list/group mutations.
type Request struct {
	Op       string              `json:"op"`
	List     string              `json:"list,omitempty"`
	Group    string              `json:"group,omitempty"`
	Changed  bool                `json:"changed,omitempty"`
	Active   []ActiveRun         `json:"active,omitempty"`
	Mutation *uci.ConfigMutation `json:"mutation,omitempty"`
	Category string              `json:"category,omitempty"`
	Path     string              `json:"path,omitempty"`
}

// Response is returned by the root broker for each Request.
type Response struct {
	OK        bool   `json:"ok"`
	Error     string `json:"error,omitempty"`
	Triggered int    `json:"triggered,omitempty"`
	Hooks     int    `json:"hooks,omitempty"`
	InUse     bool   `json:"in_use,omitempty"`
	Holder    string `json:"holder,omitempty"`
}

// ErrFrameTooLarge is returned when an IPC message exceeds MaxFrameSize.
var ErrFrameTooLarge = errors.New("broker: ipc frame too large")

func writeJSONLine(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(data)+1 > MaxFrameSize {
		return ErrFrameTooLarge
	}
	data = append(data, '\n')
	_, err = w.Write(data)
	return err
}

func readJSONLine(r *bufio.Reader, dst any) error {
	line, err := readBoundedLine(r, MaxFrameSize)
	if err != nil {
		return err
	}
	if len(line) == 0 {
		return io.EOF
	}
	return json.Unmarshal(line, dst)
}

func readBoundedLine(r *bufio.Reader, max int) ([]byte, error) {
	var buf []byte
	for {
		frag, isPrefix, err := r.ReadLine()
		if err != nil {
			if errors.Is(err, io.EOF) && len(buf) > 0 {
				return buf, nil
			}
			return nil, err
		}
		if len(buf)+len(frag) > max {
			return nil, ErrFrameTooLarge
		}
		buf = append(buf, frag...)
		if !isPrefix {
			return buf, nil
		}
	}
}

func validateNameField(field, s string) error {
	if len(s) > 128 {
		return fmt.Errorf("broker: %s exceeds maximum length", field)
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return fmt.Errorf("broker: %s contains control character", field)
		}
	}
	if strings.ContainsRune(s, '\x00') {
		return fmt.Errorf("broker: %s contains NUL byte", field)
	}
	return nil
}

func validatePathField(field, s string) error {
	if s == "" {
		return fmt.Errorf("broker: %s is empty", field)
	}
	if len(s) > 4096 {
		return fmt.Errorf("broker: %s exceeds maximum length", field)
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return fmt.Errorf("broker: %s contains control character", field)
		}
	}
	if !strings.HasPrefix(s, "/") {
		return fmt.Errorf("broker: %s must be absolute", field)
	}
	return nil
}
