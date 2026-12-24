package logging

import (
    "context"
    "log/slog"
    "os"
    "runtime/debug"
    "sync"
    "sync/atomic"
    "time"
)

// ─────────────────────────────────────────────────────────────────────────
//  Public facade
// ─────────────────────────────────────────────────────────────────────────

var (
    // L is the global logger. Read by every package. Init must be
    // called once at process start, before any worker goroutines
    // begin.
    L = newDefaultLogger()

    // level is the dynamic level. Changed through SetDebug /
    // SetLevel at any moment without rebuilding handlers. One
    // *LevelVar is shared across the whole handler chain: a change
    // is visible everywhere immediately, because the field holds a
    // reference rather than a snapshot.
    level = new(slog.LevelVar)

    // activeFormat selects FormatText or FormatJSON dynamically
    // without replacing the global L pointer.
    activeFormat atomic.Int32
)

// newDefaultLogger returns a safe default: stderr, Info level, no
// sampling. It exists so that Recover and early log calls work
// before Init is invoked.
func newDefaultLogger() *slog.Logger {
    inner := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})
    var h slog.Handler = &ctxAttrsHandler{inner: inner}
    h = &debugHandler{inner: h, level: level}
    return slog.New(h)
}

// Format selects how records are serialized.
type Format int

const (
    // FormatText is a logfmt-like text form. Convenient to read in
    // a terminal. Multi-line values (stack traces) are escaped
    // through strconv.Quote, preserving one-line-per-record at the
    // cost of readable escape sequences. For dev and debug.
    FormatText Format = iota

    // FormatJSON emits one valid JSON object per record. Newlines
    // inside fields travel as \\n, so there is no physical newline
    // in the stream. logd on OpenWRT does not split records, Loki
    // unfolds stack traces back, jq parses as usual. For production.
    FormatJSON
)

// Options configures Init.
type Options struct {
    // Sink is the destination for serialized records. Required;
    // Init panics on nil.
    Sink Sink

    // Debug is the initial state of the debug level.
    Debug bool

    // Format selects the handler. Zero value is FormatText.
    Format Format

    // Sampling, when non-nil, installs a rate limiter in front of
    // the ctxAttrs handler. See SamplingConfig.
    Sampling *SamplingConfig
}

// SamplingConfig configures the sampling handler.
type SamplingConfig struct {
    // Level is the inclusive threshold up to which sampling
    // applies. Records above the threshold pass unchanged —
    // errors are never dropped. Example: Level=Debug samples only
    // Debug; Level=Info samples Debug and Info, while Warn and
    // Error pass through.
    Level   slog.Level
    Rate    float64 // tokens per second per key
    Burst   float64 // maximum bucket capacity
    MaxKeys int     // upper bound on bucket map size
}

// Init assembles the handler chain and installs the global L.
//
// The chain, from the inside out:
//
//  Sink → Text/JSONHandler → ctxAttrsHandler → [samplingHandler] → debugHandler
//
// Why this order:
//
//   - debugHandler sits outside and decides whether to pass Debug
//     records. ctx.Value is only consulted when the global level
//     would have dropped the record anyway — that is, near the
//     exit path, not on the hot path.
//
//   - samplingHandler sits before ctxAttrsHandler: the sampling
//     key is built from (fingerprint, level, msg). Placing the
//     sampler after ctxAttrs would let request_id from the context
//     split the key into thousands of uniques, defeating sampling.
//
//   - ctxAttrsHandler sits before Text/JSONHandler: the Record is
//     augmented before serialization.
//
// # Re-invocation and Sink ownership
//
// Init may be called more than once (main.go does this: a first
// call installs a stderr sink for CLI startup, a second call in
// runDaemon installs the real sink). Init does NOT close the Sink
// installed by a previous call — the caller owns the resource and
// is responsible for closing it. See runDaemon in
// cmd/getmygeo/main.go, where the first sink is a stderr WriterSink
// whose Close is a no-op, and the second is closed via defer.
//
// # Nil Sink
//
// Init panics if opts.Sink is nil. Passing nil would produce a
// handler that crashes on the first record, deep inside the
// process and long after the misconfiguration was introduced.
// Failing at startup is the only place where the error is
// actionable.
func Init(opts Options) {
    if opts.Sink == nil {
        L.Error("logging: Init called with nil Sink")
        panic("logging: Init: nil Sink")
    }

    textH := slog.NewTextHandler(opts.Sink, &slog.HandlerOptions{Level: level})
    jsonH := slog.NewJSONHandler(opts.Sink, &slog.HandlerOptions{Level: level})
    var h slog.Handler = &dualFormatHandler{
        text:   textH,
        json:   jsonH,
        format: &activeFormat,
    }

    h = &ctxAttrsHandler{inner: h}

    if sc := opts.Sampling; sc != nil {
        h = newSamplingHandler(h, *sc)
    }

    h = &debugHandler{inner: h, level: level}

    SetFormat(opts.Format)
    L = slog.New(h)

    SetDebug(opts.Debug)
}

// SetFormat switches the output format between FormatText and
// FormatJSON. Thread-safe; may be called from any goroutine.
func SetFormat(f Format) {
    activeFormat.Store(int32(f))
}

// SetDebug enables or disables the Debug level globally.
// Thread-safe; may be called from any goroutine at any time.
func SetDebug(on bool) {
    if on {
        level.Set(slog.LevelDebug)
    } else {
        level.Set(slog.LevelInfo)
    }
}

// SetLevel installs an arbitrary level.
func SetLevel(l slog.Level) {
    level.Set(l)
}

type dualFormatHandler struct {
    text   slog.Handler
    json   slog.Handler
    format *atomic.Int32
}

func (h *dualFormatHandler) active() slog.Handler {
    if Format(h.format.Load()) == FormatJSON {
        return h.json
    }
    return h.text
}

func (h *dualFormatHandler) Enabled(ctx context.Context, l slog.Level) bool {
    return h.active().Enabled(ctx, l)
}

func (h *dualFormatHandler) Handle(ctx context.Context, r slog.Record) error {
    return h.active().Handle(ctx, r)
}

func (h *dualFormatHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
    if len(attrs) == 0 {
        return h
    }
    return &dualFormatHandler{
        text:   h.text.WithAttrs(attrs),
        json:   h.json.WithAttrs(attrs),
        format: h.format,
    }
}

func (h *dualFormatHandler) WithGroup(name string) slog.Handler {
    if name == "" {
        return h
    }
    return &dualFormatHandler{
        text:   h.text.WithGroup(name),
        json:   h.json.WithGroup(name),
        format: h.format,
    }
}

// ─────────────────────────────────────────────────────────────────────────
//  Context: per-request debug enable
// ─────────────────────────────────────────────────────────────────────────

type debugFlagKey struct{}

// WithDebug marks the context as "Debug is allowed here". The global
// level is not changed — the flag affects only records written with
// this ctx. Intended for middleware:
//
//  ctx := logging.WithDebug(r.Context())
//  next.ServeHTTP(w, r.WithContext(ctx))
func WithDebug(ctx context.Context) context.Context {
    return context.WithValue(ctx, debugFlagKey{}, true)
}

func debugEnabled(ctx context.Context) bool {
    v, _ := ctx.Value(debugFlagKey{}).(bool)
    return v
}

// ─────────────────────────────────────────────────────────────────────────
//  Context: structured attributes (request_id, trace_id, ...)
// ─────────────────────────────────────────────────────────────────────────

type ctxAttrsKey struct{}

// With adds attributes to the context. All subsequent log calls with
// this ctx receive the attributes automatically, without an explicit
// slog.String("request_id", id) on every line.
//
// Attributes accumulate in call order: those added earlier appear
// first in the output.
func With(ctx context.Context, attrs ...slog.Attr) context.Context {
    if len(attrs) == 0 {
        return ctx
    }

    // Defensive copy: the caller may have passed a slice through
    // `attrs...`, and a later mutation must not leak into the ctx.
    stored := make([]slog.Attr, len(attrs))
    copy(stored, attrs)

    existing, _ := ctx.Value(ctxAttrsKey{}).([]slog.Attr)
    if len(existing) == 0 {
        return context.WithValue(ctx, ctxAttrsKey{}, stored)
    }

    merged := make([]slog.Attr, 0, len(existing)+len(stored))
    merged = append(merged, existing...)
    merged = append(merged, stored...)
    return context.WithValue(ctx, ctxAttrsKey{}, merged)
}

// ─────────────────────────────────────────────────────────────────────────
//  debugHandler — context-aware level filter
// ─────────────────────────────────────────────────────────────────────────

type debugHandler struct {
    inner slog.Handler
    level slog.Leveler
}

func (h *debugHandler) Enabled(ctx context.Context, l slog.Level) bool {
    // Fast path: the global level passes the record. Most calls
    // exit here without touching ctx.Value.
    if l >= h.level.Level() {
        return true
    }
    // Slow path: the global level drops the record, but this is
    // Debug and the context carries the flag — pass it.
    if l >= slog.LevelDebug && debugEnabled(ctx) {
        return true
    }
    return false
}

func (h *debugHandler) Handle(ctx context.Context, r slog.Record) error {
    return h.inner.Handle(ctx, r)
}

func (h *debugHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
    if len(attrs) == 0 {
        return h
    }
    return &debugHandler{inner: h.inner.WithAttrs(attrs), level: h.level}
}

func (h *debugHandler) WithGroup(name string) slog.Handler {
    if name == "" {
        return h
    }
    return &debugHandler{inner: h.inner.WithGroup(name), level: h.level}
}

// ─────────────────────────────────────────────────────────────────────────
//  ctxAttrsHandler — automatic attributes from context
// ─────────────────────────────────────────────────────────────────────────

type ctxAttrsHandler struct {
    inner slog.Handler
}

// Enabled exists only to satisfy the interface. In the standard
// chain the outermost handler is debugHandler, so this method is
// never called on the hot path. It would matter only if the chain
// were rebuilt with a different order.
func (h *ctxAttrsHandler) Enabled(ctx context.Context, l slog.Level) bool {
    return h.inner.Enabled(ctx, l)
}

func (h *ctxAttrsHandler) Handle(ctx context.Context, r slog.Record) error {
    // ctx.Value is consulted only for records that already passed
    // Enabled — we pay for the lookup only when the record will
    // reach the Sink.
    if attrs, ok := ctx.Value(ctxAttrsKey{}).([]slog.Attr); ok {
        r.AddAttrs(attrs...)
    }
    return h.inner.Handle(ctx, r)
}

func (h *ctxAttrsHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
    if len(attrs) == 0 {
        return h
    }
    return &ctxAttrsHandler{inner: h.inner.WithAttrs(attrs)}
}

func (h *ctxAttrsHandler) WithGroup(name string) slog.Handler {
    if name == "" {
        return h
    }
    return &ctxAttrsHandler{inner: h.inner.WithGroup(name)}
}

// ─────────────────────────────────────────────────────────────────────────
//  Recover — panic capture with stack
// ─────────────────────────────────────────────────────────────────────────

// Recover intercepts a panic and logs it with the full goroutine
// stack. Returns the panic value so that the caller may re-raise it
// if needed. Used as:
//
//  defer logging.Recover(ctx)
//
// The stack is captured in the panicking goroutine before it
// unwinds — the only way to obtain a useful trace. debug.Stack()
// at the point of an ordinary error is useless: it shows where the
// log line was written, not where the error originated.
func Recover(ctx context.Context) any {
    r := recover()
    if r == nil {
        return nil
    }
    L.LogAttrs(ctx, slog.LevelError, "panic recovered",
        slog.Any("panic", r),
        slog.String("stack", string(debug.Stack())),
    )
    return r
}

// ─────────────────────────────────────────────────────────────────────────
//  LazyFunc — deferred fields via slog.LogValuer
// ─────────────────────────────────────────────────────────────────────────

// LazyFunc is a function evaluated at write time rather than at Attr
// construction. The value is computed only if the record passed
// Enabled — meaning that with Debug off, expensive lambdas are not
// invoked at all.
//
//  logging.L.Info("stats",
//      slog.Any("goroutines", logging.LazyFunc(func() slog.Value {
//          return slog.IntValue(runtime.NumGoroutine())
//      })),
//  )
type LazyFunc func() slog.Value

func (f LazyFunc) LogValue() slog.Value { return f() }

// ─────────────────────────────────────────────────────────────────────────
//  Sampling by (fingerprint, level, msg)
// ─────────────────────────────────────────────────────────────────────────

const (
    fnvOffset64 uint64 = 14695981039346656037
    fnvPrime64  uint64 = 1099511628211
)

// fnv1aString is a pure FNV-1a implementation. No allocations, no
// shared state, immune to data races. hash/maphash is deliberately
// avoided on the hot path: its thread safety across calls with the
// same Seed is not guaranteed by the documentation, and the cost of
// a mistake is a data race.
func fnv1aString(s string) uint64 {
    h := fnvOffset64
    for i := 0; i < len(s); i++ {
        h ^= uint64(s[i])
        h *= fnvPrime64
    }
    return h
}

// mix64 is the splitmix64 finalizer. It spreads entropy across all
// 64 bits, which matters for map efficiency.
func mix64(x uint64) uint64 {
    x += 0x9e3779b97f4a7c15
    x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
    x = (x ^ (x >> 27)) * 0x94d049bb133111eb
    return x ^ (x >> 31)
}

// bucketStore holds the shared state of the sampler. Every copy of
// samplingHandler holds ONE pointer to the same store, so evictions
// and budget changes are visible to all copies at once.
//
// The mutex and the map live here, not in samplingHandler. Putting
// them into the handler by value would let copies diverge — each
// would have its own lock and/or its own map, which is a data race
// (go vet copylocks) and a budget desynchronization.
type bucketStore struct {
    mu      sync.Mutex
    buckets map[uint64]*bucket
    maxKeys int
}

type bucket struct {
    tokens  float64
    last    time.Time
    dropped uint64
}

func newBucketStore(maxKeys int) *bucketStore {
    if maxKeys <= 0 {
        maxKeys = 4096
    }
    return &bucketStore{
        buckets: make(map[uint64]*bucket),
        maxKeys: maxKeys,
    }
}

// take attempts to spend one token for the given key.
//
// Returns:
//
//  ok=true,  dropped=N — the record goes to the log, N were
//                        dropped since the last accepted record
//  ok=false            — the record is dropped, the dropped
//                        counter is incremented
func (s *bucketStore) take(key uint64, rate, burst float64, now time.Time) (bool, uint64) {
    s.mu.Lock()
    defer s.mu.Unlock()

    b, exists := s.buckets[key]
    if !exists {
        if len(s.buckets) >= s.maxKeys {
            // Recreate the map rather than deleting entries.
            // Deleting frees values but does not shrink the
            // underlying bucket array of the hmap; the memory
            // stays allocated. A fresh make returns the old
            // structure to the garbage collector.
            s.buckets = make(map[uint64]*bucket, s.maxKeys/2)
        }
        b = &bucket{tokens: burst, last: now}
        s.buckets[key] = b
    }

    elapsed := now.Sub(b.last).Seconds()
    b.last = now
    b.tokens += elapsed * rate
    if b.tokens > burst {
        b.tokens = burst
    }

    if b.tokens >= 1 {
        b.tokens--
        d := b.dropped
        b.dropped = 0
        return true, d
    }

    b.dropped++
    return false, 0
}

// samplingHandler is the sampling handler. Immutable after
// construction: all mutable state (buckets, mutex) lives in
// bucketStore.
type samplingHandler struct {
    inner       slog.Handler
    rate        float64
    burst       float64
    sampleUpTo  slog.Level // inclusive; records above pass unsampled
    fingerprint uint64     // hash of static attributes from WithAttrs

    store *bucketStore // shared across all copies
    now   func() time.Time
}

func newSamplingHandler(inner slog.Handler, cfg SamplingConfig) *samplingHandler {
    return &samplingHandler{
        inner:      inner,
        rate:       cfg.Rate,
        burst:      cfg.Burst,
        sampleUpTo: cfg.Level,
        store:      newBucketStore(cfg.MaxKeys),
        now:        time.Now,
    }
}

// Enabled exists for interface completeness. In the standard chain
// slog calls Enabled only on the outermost handler (debugHandler);
// level filtering happens there.
func (h *samplingHandler) Enabled(ctx context.Context, l slog.Level) bool {
    return h.inner.Enabled(ctx, l)
}

func (h *samplingHandler) Handle(ctx context.Context, r slog.Record) error {
    // Records above the threshold pass unsampled. Error is never
    // dropped when sampleUpTo is below Error.
    if r.Level > h.sampleUpTo {
        return h.inner.Handle(ctx, r)
    }

    key := mix64(fnv1aString(r.Message) ^ h.fingerprint ^ (uint64(r.Level) << 32))

    now := h.now()
    ok, dropped := h.store.take(key, h.rate, h.burst, now)
    if !ok {
        return nil
    }

    if dropped > 0 {
        // Sampling is transparent: the surviving record carries
        // the count of drops since the last accepted one. The log
        // shows "there were N more like this" — drops are not
        // silently lost.
        r.AddAttrs(slog.Uint64("dropped_since_last", dropped))
    }
    return h.inner.Handle(ctx, r)
}

func (h *samplingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
    if len(attrs) == 0 {
        return h
    }
    return &samplingHandler{
        inner:       h.inner.WithAttrs(attrs),
        rate:        h.rate,
        burst:       h.burst,
        sampleUpTo:  h.sampleUpTo,
        fingerprint: extendFingerprint(h.fingerprint, attrs),
        store:       h.store, // shared pointer — safe to copy
        now:         h.now,
    }
}

func (h *samplingHandler) WithGroup(name string) slog.Handler {
    if name == "" {
        return h
    }
    return &samplingHandler{
        inner:       h.inner.WithGroup(name),
        rate:        h.rate,
        burst:       h.burst,
        sampleUpTo:  h.sampleUpTo,
        fingerprint: mix64(h.fingerprint ^ fnv1aString(name)),
        store:       h.store,
        now:         h.now,
    }
}

// extendFingerprint is called only from WithAttrs — never on the
// hot path.
func extendFingerprint(prev uint64, attrs []slog.Attr) uint64 {
    fp := prev
    for _, a := range attrs {
        fp = mix64(fp ^ fnv1aString(a.Key) ^ fnv1aString(a.Value.String()))
    }
    return fp
}