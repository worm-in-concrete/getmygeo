package canonical

import (
	"bytes"
	"fmt"
	"io"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"getmygeo/internal/sandbox"
)

func TestProcessChunked_MultiRunAndAttrMerge(t *testing.T) {
	dir := t.TempDir()
	sb, err := sandbox.New(sandbox.Roots{Tmp: []string{dir}})
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	defer sb.Close()

	// Duplicate domains across chunks with different @attrs, plus
	// unsorted/adjacent IPv4 and IPv6 CIDRs.
	src1 := strings.Join([]string{
		"zeta.example @ads",
		"10.0.1.0/24",
		"alpha.example @cn",
		"2001:db8:8000::/33",
		"full:api.example.com @core",
		"keyword:tracker",
		"192.0.2.1/32",
		"beta.example",
	}, "\n") + "\n"

	src2 := strings.Join([]string{
		"alpha.example @tech",
		"10.0.0.0/24",
		"zeta.example @cn",
		"2001:db8::/33",
		"10.0.0.128/25", // covered by 10.0.0.0/24 -> 10.0.0.0/23
		"exclude.example",
		"regexp:^ad\\..*\\.net$",
	}, "\n") + "\n"

	var out bytes.Buffer
	st, err := ProcessChunked(
		[]io.Reader{strings.NewReader(src1), strings.NewReader(src2)},
		&out,
		ChunkOptions{
			Sandbox:       sb,
			WorkDir:       dir,
			ChunkMemBytes: 256,
			MaxOpenFiles:  2, // forces multi-pass heap merge
			Dedup:         true,
			Aggregate:     true,
			Exclude:       []string{"exclude.example"},
			Include:       []string{"full:force.example.org"},
		},
	)
	if err != nil {
		t.Fatalf("ProcessChunked: %v", err)
	}

	want := strings.Join([]string{
		"domain:alpha.example @cn @tech",
		"domain:beta.example",
		"domain:zeta.example @ads @cn",
		"full:api.example.com @core",
		"full:force.example.org",
		"keyword:tracker",
		`regexp:^ad\..*\.net$`,
		"cidr:10.0.0.0/23",
		"cidr:192.0.2.1/32",
		"cidr:2001:db8::/32",
	}, "\n") + "\n"

	if out.String() != want {
		t.Fatalf("output mismatch:\ngot:\n%s\nwant:\n%s", out.String(), want)
	}
	if st.Domains != 7 || st.CIDRs != 3 || st.Total != 10 || st.DroppedByExclude != 1 {
		t.Fatalf("unexpected stats: %+v", st)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("leaked temp files in workdir: %v", entries)
	}
}

func TestProcessChunked_CIDRAggregationParity(t *testing.T) {
	dir := t.TempDir()
	sb, err := sandbox.New(sandbox.Roots{Tmp: []string{dir}})
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	defer sb.Close()

	var (
		b        strings.Builder
		prefixes []netip.Prefix
	)
	// Generate 256 /24 blocks in reversed order -> must collapse to 10.0.0.0/16.
	for i := 255; i >= 0; i-- {
		s := fmt.Sprintf("10.0.%d.0/24", i)
		b.WriteString(s + "\n")
		prefixes = append(prefixes, netip.MustParsePrefix(s))
	}
	// Add overlapping/adjacent IPv6.
	for _, s := range []string{"2001:db8:3::/48", "2001:db8:2::/48", "2001:db8:1::/48", "2001:db8:0::/48"} {
		b.WriteString(s + "\n")
		prefixes = append(prefixes, netip.MustParsePrefix(s))
	}

	wantAgg := AggregateCIDRs(prefixes)
	var want bytes.Buffer
	for _, p := range wantAgg {
		want.WriteString("cidr:" + p.String() + "\n")
	}

	var got bytes.Buffer
	st, err := ProcessChunked(
		[]io.Reader{strings.NewReader(b.String())},
		&got,
		ChunkOptions{
			Sandbox:       sb,
			WorkDir:       dir,
			ChunkMemBytes: 512,
			MaxOpenFiles:  3,
			Mode:          ModeIP,
			Aggregate:     true,
		},
	)
	if err != nil {
		t.Fatalf("ProcessChunked: %v", err)
	}
	if got.String() != want.String() {
		t.Fatalf("parity mismatch:\ngot:\n%s\nwant:\n%s", got.String(), want.String())
	}
	if st.CIDRs != 2 || st.Total != 2 {
		t.Fatalf("unexpected stats: %+v", st)
	}
}

func TestProcessChunked_MaxTmpBytesLimit(t *testing.T) {
	dir := t.TempDir()
	sb, err := sandbox.New(sandbox.Roots{Tmp: []string{dir}})
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	defer sb.Close()

	var b strings.Builder
	for i := 0; i < 64; i++ {
		fmt.Fprintf(&b, "host-%03d.example.com\n", i)
	}

	_, err = ProcessChunked(
		[]io.Reader{strings.NewReader(b.String())},
		io.Discard,
		ChunkOptions{
			Sandbox:       sb,
			WorkDir:       dir,
			ChunkMemBytes: 256,
			MaxOpenFiles:  2,
			MaxTmpBytes:   200,
			Dedup:         true,
		},
	)
	if err == nil {
		t.Fatal("expected MaxTmpBytes limit error, got nil")
	}
	if !strings.Contains(err.Error(), "max_tmp") && !strings.Contains(err.Error(), "limit") {
		t.Fatalf("unexpected error: %v", err)
	}

	entries, rerr := os.ReadDir(dir)
	if rerr != nil {
		t.Fatalf("ReadDir: %v", rerr)
	}
	if len(entries) != 0 {
		t.Fatalf("leaked temp files after error: %v", entries)
	}
}

func TestMemoryBudget_ConcurrentBounds(t *testing.T) {
	const total = int64(512 << 10) // 512 KiB -> at most 2 workers at minChunkBytes (256 KiB)
	budget := NewMemoryBudget(total)
	if budget.Total() != total {
		t.Fatalf("Total() = %d, want %d", budget.Total(), total)
	}

	var (
		inUse   atomic.Int64
		maxSeen atomic.Int64
		wg      sync.WaitGroup
	)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			granted, release := budget.Acquire(total)
			cur := inUse.Add(granted)
			for {
				prev := maxSeen.Load()
				if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
					break
				}
			}
			inUse.Add(-granted)
			release()
			release() // must be idempotent
		}()
	}
	wg.Wait()

	if maxSeen.Load() > total {
		t.Fatalf("budget exceeded: maxSeen=%d total=%d", maxSeen.Load(), total)
	}
	if inUse.Load() != 0 {
		t.Fatalf("budget leaked: inUse=%d", inUse.Load())
	}
}
