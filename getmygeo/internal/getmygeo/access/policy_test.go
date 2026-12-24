package access

import (
	"context"
	"testing"

	"getmygeo/internal/protocol/wireframe"
)

func TestPolicy_AccessTiers(t *testing.T) {
	p := New()
	ctx := context.Background()

	rootSocket := wireframe.Caller{
		Transport: "socket",
		Peer:      wireframe.PeerInfo{Available: true, UID: 0, GID: 0, PID: 100},
	}
	userSocket := wireframe.Caller{
		Transport: "socket",
		Peer:      wireframe.PeerInfo{Available: true, UID: 1000, GID: 1000, PID: 101},
	}
	rootRpcd := wireframe.Caller{
		Transport: "rpcd",
		Peer:      wireframe.PeerInfo{Available: true, UID: 0, GID: 0, PID: 102},
	}
	internalCaller := wireframe.Caller{
		Transport: "internal",
	}

	cases := []struct {
		name   string
		access wireframe.AccessLevel
		caller wireframe.Caller
		allow  bool
	}{
		{"read_user_socket", wireframe.AccessRead, userSocket, true},
		{"read_rpcd", wireframe.AccessRead, rootRpcd, true},
		{"write_user_socket_denied", wireframe.AccessWrite, userSocket, false},
		{"write_root_socket_allowed", wireframe.AccessWrite, rootSocket, true},
		{"write_root_rpcd_allowed", wireframe.AccessWrite, rootRpcd, true},
		{"admin_root_socket_allowed", wireframe.AccessAdmin, rootSocket, true},
		{"admin_rpcd_denied", wireframe.AccessAdmin, rootRpcd, false},
		{"admin_user_socket_denied", wireframe.AccessAdmin, userSocket, false},
		{"admin_internal_allowed", wireframe.AccessAdmin, internalCaller, true},
		{"internal_root_socket_denied", wireframe.AccessInternal, rootSocket, false},
		{"internal_rpcd_denied", wireframe.AccessInternal, rootRpcd, false},
		{"internal_allowed", wireframe.AccessInternal, internalCaller, true},
		{"unset_denied", wireframe.AccessUnset, internalCaller, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := p.Allow(ctx, tc.caller, wireframe.CommandInfo{Access: tc.access})
			if tc.allow && err != nil {
				t.Fatalf("expected allow, got error: %v", err)
			}
			if !tc.allow && err == nil {
				t.Fatalf("expected deny, got allow")
			}
		})
	}
}
