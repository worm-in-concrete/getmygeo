package canonical

import (
	"bufio"
	"container/heap"
	"fmt"
	"io"
	"net/netip"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"getmygeo/internal/sandbox"
)

const (
	// DefaultChunkMemBytes is the default global RAM budget for chunked
	// external sorting (4 MiB — safe on OpenWrt routers).
	DefaultChunkMemBytes int64 = 4 << 20

	// minChunkBytes prevents deadlock when several workers share a small
	// MemoryBudget concurrently.
	minChunkBytes int64 = 256 << 10

	// DefaultMaxOpenFiles limits how many run files a single k-way merge
	// pass holds open simultaneously (conservative for OpenWrt ulimit -n).
	DefaultMaxOpenFiles = 16
)

// MemoryBudget coordinates a shared RAM budget across concurrent chunked
// pipeline jobs so parallel updates do not multiply peak memory usage.
type MemoryBudget struct {
	total int64
	avail int64
	mu    sync.Mutex
	cond  *sync.Cond
}

// NewMemoryBudget creates a thread-safe shared byte budget. Values <= 0
// select DefaultChunkMemBytes.
func NewMemoryBudget(totalBytes int64) *MemoryBudget {
	if totalBytes <= 0 {
		totalBytes = DefaultChunkMemBytes
	}
	b := &MemoryBudget{
		total: totalBytes,
		avail: totalBytes,
	}
	b.cond = sync.NewCond(&b.mu)
	return b
}

// Total returns the configured budget capacity in bytes.
func (b *MemoryBudget) Total() int64 {
	if b == nil {
		return DefaultChunkMemBytes
	}
	return b.total
}

// Acquire reserves up to want bytes from the budget (waiting if less
// than min(want, minChunkBytes) is free) and returns the granted size
// plus an idempotent release function.
func (b *MemoryBudget) Acquire(want int64) (int64, func()) {
	if b == nil {
		if want <= 0 {
			want = DefaultChunkMemBytes
		}
		return want, func() {}
	}
	if want <= 0 || want > b.total {
		want = b.total
	}
	minNeed := want
	if minNeed > minChunkBytes {
		minNeed = minChunkBytes
	}

	b.mu.Lock()
	for b.avail < minNeed {
		b.cond.Wait()
	}
	granted := want
	if granted > b.avail {
		granted = b.avail
	}
	b.avail -= granted
	b.mu.Unlock()

	var once sync.Once
	release := func() {
		once.Do(func() {
			b.mu.Lock()
			b.avail += granted
			b.cond.Broadcast()
			b.mu.Unlock()
		})
	}
	return granted, release
}

// ChunkOptions configures ProcessChunked for bounded-memory sorting,
// deduplication, attribute merging, exclusion, and CIDR aggregation.
type ChunkOptions struct {
	// Sandbox and WorkDir confine all temporary run files strictly to
	// sandbox.Tmp within the caller's workspace (cleaned up by defer).
	Sandbox *sandbox.Sandbox
	WorkDir string

	// Budget is an optional daemon-wide RAM budget shared across workers.
	Budget *MemoryBudget

	// ChunkMemBytes sets the requested chunk buffer size (0 = default or
	// full Budget capacity).
	ChunkMemBytes int64

	// MaxOpenFiles caps the fan-in per k-way merge pass (0 = DefaultMaxOpenFiles).
	MaxOpenFiles int

	// MaxTmpBytes limits total active temporary run bytes written (0 = unlimited).
	MaxTmpBytes int64

	Mode       Mode
	AttrFilter AttrFilter
	Include    []string
	Exclude    []string
	Dedup      bool
	Aggregate  bool
	SkipBad    bool
}

// ProcessChunked sorts, deduplicates (merging @attr), excludes, and
// optionally aggregates CIDRs across sources within a strict RAM budget.
//
// If all filtered records fit within a single chunk, processing stays
// entirely in memory with zero temp files. Otherwise sorted run files
// are spilled into opts.WorkDir (sandbox.Tmp) and merged in multiple
// heap passes obeying opts.MaxOpenFiles and opts.MaxTmpBytes.
//
// Output order is strictly deterministic:
//   - domains first (sorted by Kind, then Value)
//   - CIDRs second (IPv4 before IPv6, sorted by Addr, then Bits)
func ProcessChunked(sources []io.Reader, w io.Writer, opts ChunkOptions) (Stats, error) {
	excludeSet, err := buildExcludeSet(opts.Exclude)
	if err != nil {
		return Stats{}, err
	}
	includeRules, err := parseIncludeRules(opts.Include)
	if err != nil {
		return Stats{}, err
	}

	wantChunk := opts.ChunkMemBytes
	if wantChunk <= 0 {
		if opts.Budget != nil {
			wantChunk = opts.Budget.Total()
		} else {
			wantChunk = DefaultChunkMemBytes
		}
	}
	chunkLimit, release := opts.Budget.Acquire(wantChunk)
	defer release()

	maxFanIn := opts.MaxOpenFiles
	if maxFanIn < 2 {
		maxFanIn = DefaultMaxOpenFiles
	}

	ex := &extSorter{
		opts:     opts,
		maxFanIn: maxFanIn,
		runSizes: make(map[string]int64),
	}
	defer ex.cleanup()

	var (
		stats    Stats
		chunk    []Rule
		chunkMem int64
	)

	flushChunk := func() error {
		if len(chunk) == 0 {
			return nil
		}
		if opts.Sandbox == nil || opts.WorkDir == "" {
			return fmt.Errorf("canonical extsort: sandbox and workdir required when input exceeds chunk_mem_mb")
		}
		sortRules(chunk)
		runPath, err := ex.writeRunFromSlice(chunk, opts.Aggregate)
		if err != nil {
			return err
		}
		_ = runPath
		chunk = chunk[:0]
		chunkMem = 0
		return nil
	}

	ingest := func(rule Rule) error {
		if !modeMatches(opts.Mode, rule.Kind) {
			return nil
		}
		if len(excludeSet) > 0 && excludeSet[rule.Key()] {
			stats.DroppedByExclude++
			return nil
		}
		if rule.Kind == KindCIDR {
			rule.Prefix = normalizePrefix(rule.Prefix)
			rule.Value = rule.Prefix.String()
		}
		chunk = append(chunk, rule)
		chunkMem += estimateRuleBytes(rule)
		if chunkMem >= chunkLimit {
			return flushChunk()
		}
		return nil
	}

	for srcIdx, src := range sources {
		if src == nil {
			continue
		}
		if err := ScanLines(src, func(lineNum int, line string) error {
			rule, ok, err := ParseLine(line)
			if err != nil {
				if opts.SkipBad {
					stats.SkippedInvalid++
					return nil
				}
				return fmt.Errorf("source %d line %d: %w", srcIdx+1, lineNum, err)
			}
			if !ok {
				return nil
			}
			if !opts.AttrFilter.Match(rule.Attrs) {
				stats.DroppedByAttr++
				return nil
			}
			return ingest(rule)
		}); err != nil {
			return stats, err
		}
	}

	for _, rule := range includeRules {
		if err := ingest(rule); err != nil {
			return stats, err
		}
	}

	// Fast path: everything fit in one in-memory chunk (no temp I/O).
	if len(ex.runs) == 0 {
		sortRules(chunk)
		bw := bufio.NewWriterSize(w, 32*1024)
		em := newSortedEmitter(bw, opts.Dedup || opts.Aggregate, opts.Aggregate)
		for _, r := range chunk {
			if err := em.Emit(r); err != nil {
				return stats, err
			}
		}
		if err := em.Flush(); err != nil {
			return stats, err
		}
		if err := bw.Flush(); err != nil {
			return stats, err
		}
		stats.Domains = em.domains
		stats.CIDRs = em.cidrs
		stats.Total = em.domains + em.cidrs
		return stats, nil
	}

	// Spill final partial chunk before merging runs.
	if err := flushChunk(); err != nil {
		return stats, err
	}

	// Multi-pass k-way merge honoring maxFanIn open file descriptors.
	for len(ex.runs) > ex.maxFanIn {
		batch := append([]string(nil), ex.runs[:ex.maxFanIn]...)
		ex.runs = ex.runs[ex.maxFanIn:]
		mergedPath, err := ex.mergeBatchToRun(batch, opts.Aggregate)
		if err != nil {
			return stats, err
		}
		ex.removeRuns(batch)
		ex.runs = append(ex.runs, mergedPath)
	}

	bw := bufio.NewWriterSize(w, 32*1024)
	em := newSortedEmitter(bw, opts.Dedup || opts.Aggregate, opts.Aggregate)
	if err := ex.mergeRunsInto(ex.runs, em); err != nil {
		return stats, err
	}
	if err := em.Flush(); err != nil {
		return stats, err
	}
	if err := bw.Flush(); err != nil {
		return stats, err
	}
	stats.Domains = em.domains
	stats.CIDRs = em.cidrs
	stats.Total = em.domains + em.cidrs
	return stats, nil
}

// ─────────────────────────────────────────────────────────────────────────
//  External sorter internals
// ─────────────────────────────────────────────────────────────────────────

type extSorter struct {
	opts     ChunkOptions
	maxFanIn int
	seq      int
	runs     []string
	runSizes map[string]int64
	tmpUsed  int64
}

func (e *extSorter) nextRunPath() string {
	e.seq++
	return filepath.Join(e.opts.WorkDir, fmt.Sprintf("sort-run-%05d.tmp", e.seq))
}

func (e *extSorter) accountWrite(n int64) error {
	e.tmpUsed += n
	if e.opts.MaxTmpBytes > 0 && e.tmpUsed > e.opts.MaxTmpBytes {
		return fmt.Errorf("canonical extsort: temporary workspace exceeded max_tmp_mb limit (%d bytes)", e.opts.MaxTmpBytes)
	}
	return nil
}

func (e *extSorter) writeRunFromSlice(sorted []Rule, aggregate bool) (string, error) {
	path := e.nextRunPath()
	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		bw := bufio.NewWriterSize(pw, 32*1024)
		em := newSortedEmitter(bw, true, aggregate)
		var werr error
		for _, r := range sorted {
			if werr = em.Emit(r); werr != nil {
				break
			}
		}
		if werr == nil {
			werr = em.Flush()
		}
		if werr == nil {
			werr = bw.Flush()
		}
		_ = pw.CloseWithError(werr)
		errCh <- werr
	}()

	written, wErr := e.writePipeToRun(path, pr)
	_ = pr.Close()
	encErr := <-errCh
	if wErr != nil {
		_ = e.opts.Sandbox.Remove(sandbox.Tmp, path)
		return "", wErr
	}
	if encErr != nil {
		_ = e.opts.Sandbox.Remove(sandbox.Tmp, path)
		return "", encErr
	}
	e.runs = append(e.runs, path)
	e.runSizes[path] = written
	return path, nil
}

func (e *extSorter) mergeBatchToRun(batch []string, aggregate bool) (string, error) {
	path := e.nextRunPath()
	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		bw := bufio.NewWriterSize(pw, 32*1024)
		em := newSortedEmitter(bw, true, aggregate)
		merr := e.mergeRunsInto(batch, em)
		if merr == nil {
			merr = em.Flush()
		}
		if merr == nil {
			merr = bw.Flush()
		}
		_ = pw.CloseWithError(merr)
		errCh <- merr
	}()

	written, wErr := e.writePipeToRun(path, pr)
	_ = pr.Close()
	mErr := <-errCh
	if wErr != nil {
		_ = e.opts.Sandbox.Remove(sandbox.Tmp, path)
		return "", wErr
	}
	if mErr != nil {
		_ = e.opts.Sandbox.Remove(sandbox.Tmp, path)
		return "", mErr
	}
	e.runSizes[path] = written
	return path, nil
}

func (e *extSorter) writePipeToRun(path string, r io.Reader) (int64, error) {
	cw := &limitCountingReader{r: r, max: e.opts.MaxTmpBytes - e.tmpUsed, enforce: e.opts.MaxTmpBytes > 0}
	if err := e.opts.Sandbox.WriteStream(sandbox.Tmp, path, cw); err != nil {
		return cw.n, err
	}
	if err := e.accountWrite(cw.n); err != nil {
		return cw.n, err
	}
	return cw.n, nil
}

func (e *extSorter) removeRuns(paths []string) {
	for _, p := range paths {
		if sz, ok := e.runSizes[p]; ok {
			e.tmpUsed -= sz
			if e.tmpUsed < 0 {
				e.tmpUsed = 0
			}
			delete(e.runSizes, p)
		}
		_ = e.opts.Sandbox.Remove(sandbox.Tmp, p)
	}
}

func (e *extSorter) cleanup() {
	if e.opts.Sandbox == nil {
		return
	}
	for p := range e.runSizes {
		_ = e.opts.Sandbox.Remove(sandbox.Tmp, p)
	}
	e.runSizes = make(map[string]int64)
	e.runs = nil
	e.tmpUsed = 0
}

type limitCountingReader struct {
	r       io.Reader
	n       int64
	max     int64
	enforce bool
}

func (c *limitCountingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.enforce && c.n > c.max {
		return n, fmt.Errorf("canonical extsort: temporary workspace exceeded max_tmp_mb limit")
	}
	return n, err
}

// ─────────────────────────────────────────────────────────────────────────
//  k-way merge heap
// ─────────────────────────────────────────────────────────────────────────

type runCursor struct {
	rc  io.ReadCloser
	br  *bufio.Reader
	cur Rule
}

func (c *runCursor) next() (bool, error) {
	for {
		line, err := c.br.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimRight(line, "\r\n")
			rule, ok, perr := ParseLine(line)
			if perr != nil {
				return false, perr
			}
			if ok {
				if rule.Kind == KindCIDR {
					rule.Prefix = normalizePrefix(rule.Prefix)
					rule.Value = rule.Prefix.String()
				}
				c.cur = rule
				return true, nil
			}
		}
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
}

type cursorHeap []*runCursor

func (h cursorHeap) Len() int           { return len(h) }
func (h cursorHeap) Less(i, j int) bool { return compareRules(h[i].cur, h[j].cur) < 0 }
func (h cursorHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *cursorHeap) Push(x any)        { *h = append(*h, x.(*runCursor)) }
func (h *cursorHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	*h = old[:n-1]
	return item
}

func (e *extSorter) mergeRunsInto(paths []string, em *sortedEmitter) error {
	cursors := make([]*runCursor, 0, len(paths))
	defer func() {
		for _, c := range cursors {
			_ = c.rc.Close()
		}
	}()

	h := &cursorHeap{}
	heap.Init(h)

	for _, p := range paths {
		rc, err := e.opts.Sandbox.Open(sandbox.Tmp, p)
		if err != nil {
			return err
		}
		cur := &runCursor{
			rc: rc,
			br: bufio.NewReaderSize(rc, 32*1024),
		}
		cursors = append(cursors, cur)
		ok, err := cur.next()
		if err != nil {
			return err
		}
		if ok {
			heap.Push(h, cur)
		}
	}

	for h.Len() > 0 {
		cur := heap.Pop(h).(*runCursor)
		if err := em.Emit(cur.cur); err != nil {
			return err
		}
		ok, err := cur.next()
		if err != nil {
			return err
		}
		if ok {
			heap.Push(h, cur)
		}
	}
	return nil
}

// ─────────────────────────────────────────────────────────────────────────
//  Streaming sorted deduplicator & CIDR aggregator
// ─────────────────────────────────────────────────────────────────────────

type sortedEmitter struct {
	bw        *bufio.Writer
	dedup     bool
	aggregate bool

	hasDomain bool
	curDomain Rule

	hasExactCIDR bool
	curCIDR      netip.Prefix

	// Bounded collapse stacks: <= 32 entries for IPv4, <= 128 for IPv6.
	v4Stack []netip.Prefix
	v6Stack []netip.Prefix

	domains int
	cidrs   int
}

func newSortedEmitter(bw *bufio.Writer, dedup, aggregate bool) *sortedEmitter {
	return &sortedEmitter{
		bw:        bw,
		dedup:     dedup,
		aggregate: aggregate,
	}
}

func (s *sortedEmitter) Emit(r Rule) error {
	if r.Kind.IsDomain() {
		if !s.dedup {
			return s.writeDomain(r)
		}
		if !s.hasDomain {
			s.curDomain = cloneRuleAttrs(r)
			s.hasDomain = true
			return nil
		}
		if s.curDomain.Kind == r.Kind && s.curDomain.Value == r.Value {
			s.curDomain.Attrs = mergeAttrs(s.curDomain.Attrs, r.Attrs)
			return nil
		}
		if err := s.writeDomain(s.curDomain); err != nil {
			return err
		}
		s.curDomain = cloneRuleAttrs(r)
		return nil
	}

	// Entering CIDR stream: flush any buffered domain first.
	if s.hasDomain {
		if err := s.writeDomain(s.curDomain); err != nil {
			return err
		}
		s.hasDomain = false
	}

	p := normalizePrefix(r.Prefix)
	if !p.IsValid() {
		return nil
	}

	if s.aggregate {
		if p.Addr().Is4() {
			s.v4Stack = pushAggregatePrefix(s.v4Stack, p)
		} else {
			if len(s.v4Stack) > 0 {
				if err := s.flushStack(s.v4Stack); err != nil {
					return err
				}
				s.v4Stack = s.v4Stack[:0]
			}
			s.v6Stack = pushAggregatePrefix(s.v6Stack, p)
		}
		return nil
	}

	if s.dedup {
		if s.hasExactCIDR && s.curCIDR == p {
			return nil
		}
		s.curCIDR = p
		s.hasExactCIDR = true
	}
	return s.writeCIDR(p)
}

func (s *sortedEmitter) Flush() error {
	if s.hasDomain {
		if err := s.writeDomain(s.curDomain); err != nil {
			return err
		}
		s.hasDomain = false
	}
	if len(s.v4Stack) > 0 {
		if err := s.flushStack(s.v4Stack); err != nil {
			return err
		}
		s.v4Stack = s.v4Stack[:0]
	}
	if len(s.v6Stack) > 0 {
		if err := s.flushStack(s.v6Stack); err != nil {
			return err
		}
		s.v6Stack = s.v6Stack[:0]
	}
	return nil
}

func (s *sortedEmitter) flushStack(stack []netip.Prefix) error {
	for _, p := range stack {
		if err := s.writeCIDR(p); err != nil {
			return err
		}
	}
	return nil
}

func (s *sortedEmitter) writeDomain(r Rule) error {
	if _, err := s.bw.WriteString(r.Format()); err != nil {
		return err
	}
	if err := s.bw.WriteByte('\n'); err != nil {
		return err
	}
	s.domains++
	return nil
}

func (s *sortedEmitter) writeCIDR(p netip.Prefix) error {
	if _, err := s.bw.WriteString("cidr:"); err != nil {
		return err
	}
	if _, err := s.bw.WriteString(p.Masked().String()); err != nil {
		return err
	}
	if err := s.bw.WriteByte('\n'); err != nil {
		return err
	}
	s.cidrs++
	return nil
}

func pushAggregatePrefix(stack []netip.Prefix, cur netip.Prefix) []netip.Prefix {
	if len(stack) > 0 && prefixContains(stack[len(stack)-1], cur) {
		return stack
	}
	stack = append(stack, cur)
	for len(stack) >= 2 {
		merged, ok := mergeSiblings(stack[len(stack)-2], stack[len(stack)-1])
		if !ok {
			break
		}
		stack[len(stack)-2] = merged
		stack = stack[:len(stack)-1]
	}
	return stack
}

func cloneRuleAttrs(r Rule) Rule {
	if len(r.Attrs) > 0 {
		cp := make([]string, len(r.Attrs))
		copy(cp, r.Attrs)
		r.Attrs = cp
	}
	return r
}

func estimateRuleBytes(r Rule) int64 {
	if r.Kind == KindCIDR {
		return 48
	}
	n := int64(64 + len(r.Value))
	for _, a := range r.Attrs {
		n += int64(len(a) + 8)
	}
	return n
}

func sortRules(rules []Rule) {
	if len(rules) < 2 {
		return
	}
	sort.Slice(rules, func(i, j int) bool {
		return compareRules(rules[i], rules[j]) < 0
	})
}

func compareRules(a, b Rule) int {
	aIP := a.Kind == KindCIDR
	bIP := b.Kind == KindCIDR
	if aIP != bIP {
		if !aIP {
			return -1
		}
		return 1
	}
	if !aIP {
		if a.Kind != b.Kind {
			if a.Kind < b.Kind {
				return -1
			}
			return 1
		}
		if a.Value < b.Value {
			return -1
		}
		if a.Value > b.Value {
			return 1
		}
		return 0
	}
	ap := normalizePrefix(a.Prefix)
	bp := normalizePrefix(b.Prefix)
	if ap.Addr().Is4() != bp.Addr().Is4() {
		if ap.Addr().Is4() {
			return -1
		}
		return 1
	}
	if c := ap.Addr().Compare(bp.Addr()); c != 0 {
		return c
	}
	if ap.Bits() < bp.Bits() {
		return -1
	}
	if ap.Bits() > bp.Bits() {
		return 1
	}
	return 0
}
