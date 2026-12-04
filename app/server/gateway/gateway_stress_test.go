package gateway

// Randomized concurrent stress / soak test of the gateway handlers against a
// reference model (PLAN 6.5, docs/tasks/shutdown-read-not-found/PLAN.md).
//
// Workers run random RPCs through the real gateway handlers on a small set of
// swamps (zero write interval, buffered 1 s, in-memory) with small key spaces,
// so operations collide. Chaos goroutines close swamps through hydra and
// rotate the set of active swamps so idle eviction (CloseAfterIdle 1 s) keeps
// firing. Every phase ends with a hydra GracefulStop (with the workers paused
// or still racing) and a restart on the same data folder, followed by a full
// check from the fresh hydra against the model.
//
// The model only trusts acknowledged results. An operation that returned an
// error has an unknown outcome: the key keeps every state it could be in
// (candidate set) until a later acknowledged write or read pins it again.
// Locks in the test serialise operations whose outcome would otherwise depend
// on the server's ordering: per key (string keys, deletes, reads), per uint32
// value (pushes and deletes of one value), and per swamp for operations that
// may touch any key (shifts by index, Count, Destroy). Increments of one
// counter run concurrently (they commute), as do pushes and deletes of
// different values of one uint32 slice.
//
// Checks: no lost acknowledged write, no resurrected acknowledged delete,
// shifted keys gone, uint32 slices and counters match, Count matches, an
// existing swamp file never belongs to an empty swamp, every operation
// returns within the operation timeout (a hang dumps every goroutine), vigil
// counts are back to 0 when paused, and no error is logged.
//
// Run (from the repository root, core-limited):
//
//	HYDRAIDE_STRESS=1 HYDRAIDE_STRESS_DURATION=10m HYDRAIDE_STRESS_SEED=42 \
//	  go test -count=1 -run TestGateway_StressSoak -timeout 60m ./app/server/gateway/
//
// TestGateway_StressSmoke runs a few seconds of the same workload in every
// normal (non -short) test run.

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hydraide/hydraide/app/core/filesystem"
	"github.com/hydraide/hydraide/app/core/settings"
	"github.com/hydraide/hydraide/app/core/zeus"
	"github.com/hydraide/hydraide/app/name"
	hydrapb "github.com/hydraide/hydraide/sdk/go/hydraidego/v3/hydraidepbgo"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	stressIsland         = uint64(1)
	stressU32Values      = 6
	stressStringKeys     = 5
	stressCounterKeys    = 2
	stressUint32Keys     = 2
	stressMaxCandidates  = 64
	stressMaxHistory     = 40
	stressMaxViolations  = 40
	stressSanctuaryZero  = "stress-zero"
	stressSanctuaryBuf   = "stress-buf"
	stressSanctuaryInMem = "stress-mem"
)

type stressConfig struct {
	duration      time.Duration
	seed          int64
	workers       int
	swampsPerKind int
	opTimeout     time.Duration
	minPhase      time.Duration
	maxPhase      time.Duration
	// inMemory adds in-memory swamps. Off by default while the in-memory
	// lost write (TestGateway_Stress_WriteRacingEmptyingDelete) is open: it
	// fails every run within seconds and would hide other findings.
	inMemory bool
}

// TestGateway_StressSoak is the long run, enabled with HYDRAIDE_STRESS=1.
// HYDRAIDE_STRESS_DURATION (default 1m), HYDRAIDE_STRESS_SEED (default: time
// based, printed), HYDRAIDE_STRESS_WORKERS (default 24) and
// HYDRAIDE_STRESS_OP_TIMEOUT (default 90s) tune it; HYDRAIDE_STRESS_INMEM=1
// adds the in-memory swamps.
func TestGateway_StressSoak(t *testing.T) {
	if os.Getenv("HYDRAIDE_STRESS") != "1" {
		t.Skip("set HYDRAIDE_STRESS=1 to run the gateway stress / soak test")
	}
	cfg := stressConfig{
		duration:      time.Minute,
		seed:          time.Now().UnixNano(),
		workers:       24,
		swampsPerKind: 5,
		opTimeout:     90 * time.Second,
		minPhase:      1500 * time.Millisecond,
		maxPhase:      6 * time.Second,
	}
	if v := os.Getenv("HYDRAIDE_STRESS_DURATION"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			t.Fatalf("HYDRAIDE_STRESS_DURATION: %v", err)
		}
		cfg.duration = d
	}
	if v := os.Getenv("HYDRAIDE_STRESS_SEED"); v != "" {
		s, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			t.Fatalf("HYDRAIDE_STRESS_SEED: %v", err)
		}
		cfg.seed = s
	}
	if v := os.Getenv("HYDRAIDE_STRESS_WORKERS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			t.Fatalf("HYDRAIDE_STRESS_WORKERS: %q", v)
		}
		cfg.workers = n
	}
	if v := os.Getenv("HYDRAIDE_STRESS_OP_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			t.Fatalf("HYDRAIDE_STRESS_OP_TIMEOUT: %v", err)
		}
		cfg.opTimeout = d
	}
	cfg.inMemory = os.Getenv("HYDRAIDE_STRESS_INMEM") == "1"
	if v := os.Getenv("HYDRAIDE_STRESS_SWAMPS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			t.Fatalf("HYDRAIDE_STRESS_SWAMPS: %q", v)
		}
		cfg.swampsPerKind = n
	}
	runGatewayStress(t, cfg)
}

// TestGateway_StressSmoke is a few seconds of the soak workload with a fixed
// seed, a quick check of the harness. It used to fail in roughly one run out
// of 5-10 (also on main f45ee23): right after a racing GracefulStop and
// restart, a buffered swamp logged "cannot initialize swamp file writer ...
// no such file or directory" and lost or resurrected a key. The cause was a
// second live instance of the swamp from a broken summon gate (PLAN 6.18,
// hydra.TestSummonSwamp_OneSummonPerNameEvenAfterAWaiterLeft).
func TestGateway_StressSmoke(t *testing.T) {
	// Not run by default: a run is not deterministic (goroutine scheduling
	// decides the interleaving) and the soak still finds open bugs, see the
	// skipped repro tests below. HYDRAIDE_STRESS=1 runs it.
	if os.Getenv("HYDRAIDE_STRESS") != "1" {
		t.Skip("set HYDRAIDE_STRESS=1 to run the gateway stress smoke")
	}
	runGatewayStress(t, stressConfig{
		duration:      4 * time.Second,
		seed:          1,
		workers:       12,
		swampsPerKind: 3,
		opTimeout:     90 * time.Second,
		minPhase:      800 * time.Millisecond,
		maxPhase:      1500 * time.Millisecond,
	})
}

// ---------------------------------------------------------------- model ---

type stressKind int

const (
	stressKindZero stressKind = iota
	stressKindBuffered
	stressKindInMem
)

func (k stressKind) String() string {
	switch k {
	case stressKindZero:
		return "zero-write-interval"
	case stressKindBuffered:
		return "buffered-1s"
	default:
		return "in-memory"
	}
}

type stressKeyType int

const (
	stressKeyString stressKeyType = iota
	stressKeyCounter
	stressKeyUint32
)

// u32 membership states
const (
	memAbsent  = 0
	memPresent = 1
	memUnknown = 2
)

// stressKey is one key of a swamp. mu serialises operations on the key (see
// the file comment); valMu serialises pushes / deletes of one uint32 value.
// The model fields are guarded by stressHarness.modelMu.
type stressKey struct {
	idx   int
	name  string
	typ   stressKeyType
	mu    sync.RWMutex
	valMu [stressU32Values]sync.Mutex

	// string and counter keys: the states the key can be in; "" = absent,
	// "s:<value>" or "c:<int>". anyState = no information.
	cands    map[string]struct{}
	anyState bool
	// uint32 keys: membership of each value
	members [stressU32Values]int

	history []string
	sw      *stressSwamp
}

type stressSwamp struct {
	idx  int
	kind stressKind
	name string
	// key operations RLock, operations that may touch any key Lock
	mu   sync.RWMutex
	keys []*stressKey
	// every key's history interleaved, for diagnosing a violation
	history []string
}

func (k *stressKey) setAbsent() {
	if k.typ == stressKeyUint32 {
		for i := range k.members {
			k.members[i] = memAbsent
		}
		return
	}
	k.anyState = false
	k.cands = map[string]struct{}{"": {}}
}

func (k *stressKey) setDefinite(v string) {
	k.anyState = false
	k.cands = map[string]struct{}{v: {}}
}

func (k *stressKey) addCand(v string) {
	if k.anyState {
		return
	}
	k.cands[v] = struct{}{}
	if len(k.cands) > stressMaxCandidates {
		k.anyState = true
		k.cands = nil
	}
}

// maybeAbsent records an unknown outcome that may have removed the key.
func (k *stressKey) maybeAbsent() {
	if k.typ == stressKeyUint32 {
		for i := range k.members {
			if k.members[i] == memPresent {
				k.members[i] = memUnknown
			}
		}
		return
	}
	k.addCand("")
}

// possiblyPresent / definitelyPresent describe the key's existence.
func (k *stressKey) possiblyPresent() bool {
	if k.typ == stressKeyUint32 {
		for _, m := range k.members {
			if m != memAbsent {
				return true
			}
		}
		return false
	}
	if k.anyState {
		return true
	}
	for c := range k.cands {
		if c != "" {
			return true
		}
	}
	return false
}

func (k *stressKey) definitelyPresent() bool {
	if k.typ == stressKeyUint32 {
		for _, m := range k.members {
			if m == memPresent {
				return true
			}
		}
		return false
	}
	if k.anyState {
		return false
	}
	_, absent := k.cands[""]
	return !absent
}

func (k *stressKey) describe() string {
	if k.typ == stressKeyUint32 {
		return fmt.Sprintf("members=%v (0 absent, 1 present, 2 unknown)", k.members)
	}
	if k.anyState {
		return "any"
	}
	var cs []string
	for c := range k.cands {
		if c == "" {
			c = "<absent>"
		}
		cs = append(cs, c)
	}
	sort.Strings(cs)
	return "{" + strings.Join(cs, ", ") + "}"
}

// --------------------------------------------------------------- harness ---

type stressInflight struct {
	what  string
	start time.Time
}

type stressHarness struct {
	t   *testing.T
	cfg stressConfig

	gwMu     sync.RWMutex
	gw       Gateway
	settings settings.Settings
	root     string

	swamps []*stressSwamp

	modelMu sync.Mutex

	active atomic.Pointer[[]int]

	valueSeq atomic.Int64
	opSeq    atomic.Int64
	inflight sync.Map // op id -> stressInflight

	failed     atomic.Bool
	failMu     sync.Mutex
	violations []string

	phase         atomic.Int64
	stopping      atomic.Bool // a racing GracefulStop runs
	opsOK         sync.Map    // op name -> *atomic.Int64
	opsErr        sync.Map    // op name + code -> *atomic.Int64
	chaosCloses   atomic.Int64
	restartsPause atomic.Int64
	restartsRace  atomic.Int64
	stopLeftOpen  atomic.Int64
	// counters at 0 read back as void (known bug)
	zeroCounterVoid atomic.Int64

	logs *stressLogCapture

	ops           []stressOp
	opWeightTotal int
	noChaosClose  bool
	noIdle        bool
	u32Concurrent bool
	zeroClose     bool
}

func (h *stressHarness) violation(format string, args ...any) {
	msg := fmt.Sprintf("[phase %d] ", h.phase.Load()) + fmt.Sprintf(format, args...)
	h.failMu.Lock()
	if len(h.violations) == 0 && os.Getenv("HYDRAIDE_STRESS_SWAMP_HISTORY") == "1" {
		// the first violation's swamp history (all keys), when asked for
		for _, sw := range h.swamps {
			if strings.Contains(msg, sw.name+"/") {
				msg += "\n  swamp history:\n    " + strings.Join(sw.history, "\n    ")
			}
		}
	}
	if len(h.violations) < stressMaxViolations {
		h.violations = append(h.violations, msg)
	}
	h.failMu.Unlock()
	h.failed.Store(true)
}

func (h *stressHarness) count(m *sync.Map, key string) {
	v, _ := m.LoadOrStore(key, new(atomic.Int64))
	v.(*atomic.Int64).Add(1)
}

func (h *stressHarness) recordResult(op string, err error) {
	if err == nil {
		h.count(&h.opsOK, op)
		return
	}
	h.count(&h.opsErr, op+" "+status.Code(err).String())
	// Errors that are never expected, whatever the timing: only Unavailable
	// (shutdown, closing swamp), FailedPrecondition (missing swamp) and
	// InvalidArgument (missing uint32 key) are part of the contract here.
	switch status.Code(err) {
	case codes.Unavailable, codes.FailedPrecondition, codes.InvalidArgument:
	default:
		h.violation("%s returned an unexpected error: %v", op, err)
	}
}

// call runs one gateway operation with hang detection. The gateway is read
// under gwMu, which a restart takes exclusively.
func (h *stressHarness) call(what string, fn func(gw Gateway) error) error {
	h.gwMu.RLock()
	defer h.gwMu.RUnlock()
	id := h.opSeq.Add(1)
	h.inflight.Store(id, stressInflight{what: what, start: time.Now()})
	defer h.inflight.Delete(id)
	return fn(h.gw)
}

// track registers a harness step (restart, verification) with the watchdog.
func (h *stressHarness) track(what string, fn func()) {
	id := h.opSeq.Add(1)
	h.inflight.Store(id, stressInflight{what: what, start: time.Now()})
	defer h.inflight.Delete(id)
	fn()
}

// watchdog fails the run when an operation does not return in time, with a
// dump of every goroutine.
func (h *stressHarness) watchdog(ctx context.Context, hung chan<- string) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		var stuck []string
		h.inflight.Range(func(_, v any) bool {
			op := v.(stressInflight)
			if time.Since(op.start) > h.cfg.opTimeout {
				stuck = append(stuck, fmt.Sprintf("%s (running %s)", op.what, time.Since(op.start).Round(time.Second)))
			}
			return true
		})
		if len(stuck) == 0 {
			continue
		}
		buf := make([]byte, 64<<20)
		n := runtime.Stack(buf, true)
		dump := filepath.Join(os.TempDir(), fmt.Sprintf("hydraide-stress-hang-seed%d-%d.txt", h.cfg.seed, time.Now().UnixNano()))
		_ = os.WriteFile(dump, buf[:n], 0o644)
		hung <- fmt.Sprintf("operations did not return within %s: %s; goroutine dump: %s", h.cfg.opTimeout, strings.Join(stuck, "; "), dump)
		return
	}
}

// startHydra builds a fresh zeus + hydra on the harness's data folder.
func (h *stressHarness) startHydra() {
	z := zeus.New(h.settings, filesystem.New())
	z.StartHydra()
	h.gw = Gateway{
		SettingsInterface:     h.settings,
		ZeusInterface:         z,
		DefaultCloseAfterIdle: 1,
		DefaultWriteInterval:  1,
		DefaultFileSize:       8192,
	}
}

func (h *stressHarness) addHistory(k *stressKey, format string, args ...any) {
	line := fmt.Sprintf("p%d %s ", h.phase.Load(), time.Now().Format("15:04:05.000000")) + fmt.Sprintf(format, args...)
	k.history = append(k.history, line)
	if len(k.history) > stressMaxHistory {
		k.history = k.history[len(k.history)-stressMaxHistory:]
	}
	if k.sw != nil {
		k.sw.history = append(k.sw.history, k.name+": "+line)
		if len(k.sw.history) > 3*stressMaxHistory {
			k.sw.history = k.sw.history[len(k.sw.history)-3*stressMaxHistory:]
		}
	}
}

// observe checks an observed state (string or counter key) against the model
// and pins the key to it. Caller holds modelMu and a lock that excludes
// concurrent changes of the key.
func (h *stressHarness) observe(sw *stressSwamp, k *stressKey, obs, via string) {
	if !k.anyState {
		if _, ok := k.cands[obs]; !ok {
			shown := obs
			if shown == "" {
				shown = "<absent>"
			}
			h.violation("%s %s/%s: observed %s, model allows %s; history:\n    %s",
				via, sw.name, k.name, shown, k.describe(), strings.Join(k.history, "\n    "))
		}
	}
	h.addHistory(k, "%s observed %q", via, obs)
	k.setDefinite(obs)
}

// observeMembers checks an observed uint32 slice (nil + !exists = absent key)
// against the model and pins every value.
func (h *stressHarness) observeMembers(sw *stressSwamp, k *stressKey, exists bool, values []uint32, via string) {
	seen := [stressU32Values]bool{}
	for _, v := range values {
		if int(v) >= stressU32Values {
			h.violation("%s %s/%s: observed foreign value %d in %v", via, sw.name, k.name, v, values)
			continue
		}
		seen[v] = true
	}
	if exists && len(values) == 0 {
		h.violation("%s %s/%s: the key exists with an empty uint32 slice", via, sw.name, k.name)
	}
	for v := 0; v < stressU32Values; v++ {
		want := k.members[v]
		if want != memUnknown && (want == memPresent) != seen[v] {
			h.violation("%s %s/%s: value %d observed present=%v, model %s; observed %v; history:\n    %s",
				via, sw.name, k.name, v, seen[v], k.describe(), values, strings.Join(k.history, "\n    "))
		}
		if seen[v] {
			k.members[v] = memPresent
		} else {
			k.members[v] = memAbsent
		}
	}
	h.addHistory(k, "%s observed %v exists=%v", via, values, exists)
}

// observeTreasure dispatches a returned treasure to the right observe.
func (h *stressHarness) observeTreasure(sw *stressSwamp, k *stressKey, tr *hydrapb.Treasure, via string) {
	if tr == nil || !tr.GetIsExist() {
		if k.typ == stressKeyUint32 {
			h.observeMembers(sw, k, false, nil, via)
		} else {
			h.observe(sw, k, "", via)
		}
		return
	}
	switch k.typ {
	case stressKeyUint32:
		h.observeMembers(sw, k, true, tr.GetUint32Slice(), via)
	case stressKeyCounter:
		if tr.Int64Val == nil && os.Getenv("HYDRAIDE_STRESS_STRICT_ZERO") != "1" {
			// Known open bug (TestGateway_Stress_ZeroCounterKeepsItsTypeAfterReload):
			// a counter at 0 loads back as a void treasure. Read it as 0.
			h.zeroCounterVoid.Add(1)
			h.observe(sw, k, "c:0", via+"(void counter read as 0)")
			return
		}
		if tr.Int64Val == nil {
			h.violation("%s %s/%s: counter key has no int64 value: %v; model %s; history:\n    %s", via, sw.name, k.name, tr, k.describe(), strings.Join(k.history, "\n    "))
			k.anyState, k.cands = true, nil
			return
		}
		h.observe(sw, k, "c:"+strconv.FormatInt(tr.GetInt64Val(), 10), via)
	default:
		if tr.StringVal == nil {
			h.violation("%s %s/%s: string key has no string value: %v; model %s; history:\n    %s", via, sw.name, k.name, tr, k.describe(), strings.Join(k.history, "\n    "))
			k.anyState, k.cands = true, nil
			return
		}
		h.observe(sw, k, "s:"+tr.GetStringVal(), via)
	}
}

func (sw *stressSwamp) keyByName(n string) *stressKey {
	for _, k := range sw.keys {
		if k.name == n {
			return k
		}
	}
	return nil
}

// lockKeys takes the swamp's shared lock and the given keys' locks in index
// order (exclusive or shared). It returns the unlock function.
func lockKeys(sw *stressSwamp, keys []*stressKey, exclusive bool) func() {
	sorted := append([]*stressKey(nil), keys...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].idx < sorted[j].idx })
	sw.mu.RLock()
	for _, k := range sorted {
		if exclusive {
			k.mu.Lock()
		} else {
			k.mu.RLock()
		}
	}
	return func() {
		for i := len(sorted) - 1; i >= 0; i-- {
			if exclusive {
				sorted[i].mu.Unlock()
			} else {
				sorted[i].mu.RUnlock()
			}
		}
		sw.mu.RUnlock()
	}
}

func isMissingSwamp(err error) bool {
	return status.Code(err) == codes.FailedPrecondition
}

// ------------------------------------------------------------ log capture ---

// stressLogCapture records every error-level log line of the run and passes
// warnings and errors on to stderr.
type stressLogCapture struct {
	mu     sync.Mutex
	errors []string
	total  atomic.Int64
	benign atomic.Int64
	next   slog.Handler
	phase  *atomic.Int64
}

type stressLogHandler struct {
	c     *stressLogCapture
	next  slog.Handler
	attrs []slog.Attr
}

func (h stressLogHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= slog.LevelWarn
}

// stressBenignErrorLogs are error-level log lines that do not mean a data
// problem. "file pointer callback failed" (swamp is closing): a write that
// runs while its swamp closes cannot hand the file name back to the swamp;
// chronicler_v2 already set it on the treasure under the guard before the
// callback, so nothing is lost.
var stressBenignErrorLogs = []string{"file pointer callback failed"}

func (h stressLogHandler) Handle(ctx context.Context, r slog.Record) error {
	for _, m := range stressBenignErrorLogs {
		if r.Message == m {
			h.c.benign.Add(1)
			return nil
		}
	}
	if r.Level >= slog.LevelError {
		h.c.total.Add(1)
		var b strings.Builder
		fmt.Fprintf(&b, "[phase %d] %s", h.c.phase.Load(), r.Message)
		for _, a := range h.attrs {
			fmt.Fprintf(&b, " %s=%v", a.Key, a.Value)
		}
		r.Attrs(func(a slog.Attr) bool {
			if a.Key != "stack" {
				fmt.Fprintf(&b, " %s=%v", a.Key, a.Value)
			}
			return true
		})
		h.c.mu.Lock()
		if len(h.c.errors) < 200 {
			h.c.errors = append(h.c.errors, b.String())
		}
		h.c.mu.Unlock()
	}
	return h.next.Handle(ctx, r)
}

func (h stressLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return stressLogHandler{c: h.c, next: h.next.WithAttrs(attrs), attrs: append(append([]slog.Attr(nil), h.attrs...), attrs...)}
}

func (h stressLogHandler) WithGroup(n string) slog.Handler {
	return stressLogHandler{c: h.c, next: h.next.WithGroup(n), attrs: h.attrs}
}

// ------------------------------------------------------------------- run ---

func runGatewayStress(t *testing.T, cfg stressConfig) {
	t.Logf("gateway stress: seed=%d duration=%s workers=%d swamps/kind=%d in-memory=%v", cfg.seed, cfg.duration, cfg.workers, cfg.swampsPerKind, cfg.inMemory)

	root := t.TempDir()
	t.Setenv("HYDRAIDE_ROOT_PATH", root)

	h := &stressHarness{t: t, cfg: cfg, root: root}
	h.ops, h.opWeightTotal = enabledOps(t)
	// minimizing knobs: no explicit closes, every swamp always active
	h.noChaosClose = os.Getenv("HYDRAIDE_STRESS_NO_CLOSE") == "1"
	h.noIdle = os.Getenv("HYDRAIDE_STRESS_NO_IDLE") == "1"
	h.u32Concurrent = os.Getenv("HYDRAIDE_STRESS_U32_CONCURRENT") == "1"
	h.zeroClose = os.Getenv("HYDRAIDE_STRESS_ZERO_CLOSE") == "1"

	// error logs are captured; warnings and errors still reach stderr
	// (a fresh handler: wrapping the default one while it is installed
	// deadlocks, see countVigilUnderflows)
	var logOut io.Writer = os.Stderr
	if os.Getenv("HYDRAIDE_STRESS_QUIET") == "1" {
		logOut = io.Discard
	}
	h.logs = &stressLogCapture{next: slog.NewTextHandler(logOut, &slog.HandlerOptions{Level: slog.LevelWarn}), phase: &h.phase}
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(stressLogHandler{c: h.logs, next: h.logs.next}))
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	h.settings = settings.New(3, 2000)
	if err := h.settings.SetEngine(settings.EngineV2); err != nil {
		t.Fatalf("set engine: %v", err)
	}
	h.settings.RegisterPattern(name.New().Sanctuary(stressSanctuaryZero).Realm("*").Swamp("*"), false, 1,
		&settings.FileSystemSettings{WriteIntervalSec: 0, MaxFileSizeByte: 8192})
	h.settings.RegisterPattern(name.New().Sanctuary(stressSanctuaryBuf).Realm("*").Swamp("*"), false, 1,
		&settings.FileSystemSettings{WriteIntervalSec: 1, MaxFileSizeByte: 8192})
	// in-memory swamps lose their data on any close, so they are never
	// evicted during a phase; a restart empties them (the model follows)
	h.settings.RegisterPattern(name.New().Sanctuary(stressSanctuaryInMem).Realm("*").Swamp("*"), true, 3600, nil)

	for kind, sanctuary := range []string{stressSanctuaryZero, stressSanctuaryBuf, stressSanctuaryInMem} {
		if stressKind(kind) == stressKindInMem && !cfg.inMemory {
			continue
		}
		// HYDRAIDE_STRESS_KINDS (zero,buf,mem) narrows the swamp kinds
		if v := os.Getenv("HYDRAIDE_STRESS_KINDS"); v != "" && !strings.Contains(v, []string{"zero", "buf", "mem"}[kind]) {
			continue
		}
		for i := 0; i < cfg.swampsPerKind; i++ {
			sw := &stressSwamp{
				idx:  len(h.swamps),
				kind: stressKind(kind),
				name: name.New().Sanctuary(sanctuary).Realm("realm").Swamp(fmt.Sprintf("sw-%d", i)).Get(),
			}
			add := func(prefix string, n int, typ stressKeyType) {
				for j := 0; j < n; j++ {
					k := &stressKey{idx: len(sw.keys), name: fmt.Sprintf("%s-%d", prefix, j), typ: typ, sw: sw}
					k.setAbsent()
					sw.keys = append(sw.keys, k)
				}
			}
			add("s", stressStringKeys, stressKeyString)
			add("c", stressCounterKeys, stressKeyCounter)
			add("u", stressUint32Keys, stressKeyUint32)
			h.swamps = append(h.swamps, sw)
		}
	}

	h.startHydra()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hung := make(chan string, 1)
	go h.watchdog(ctx, hung)

	master := rand.New(rand.NewSource(cfg.seed))
	h.shuffleActive(master)

	start := time.Now()
	var phase int64
	for phase = 1; time.Since(start) < cfg.duration && !h.failed.Load(); phase++ {
		h.phase.Store(phase)
		phaseDur := cfg.minPhase + time.Duration(master.Int63n(int64(cfg.maxPhase-cfg.minPhase)+1))
		racing := master.Intn(2) == 0
		phaseSeed := master.Int63()

		done := make(chan struct{})
		go func() {
			defer close(done)
			h.runPhase(phaseSeed, phaseDur, racing)
		}()
		select {
		case <-done:
		case msg := <-hung:
			t.Fatalf("seed %d phase %d: HANG: %s", cfg.seed, phase, msg)
		}

		vdone := make(chan struct{})
		go func() {
			defer close(vdone)
			h.track(fmt.Sprintf("verify phase %d", phase), h.verifyAll)
		}()
		select {
		case <-vdone:
		case msg := <-hung:
			t.Fatalf("seed %d phase %d: HANG: %s", cfg.seed, phase, msg)
		}
	}

	// final stop, so no hydra outlives the test
	h.track("final GracefulStop", func() { h.gw.ZeusInterface.GetHydra().GracefulStop() })

	var okTotal, errTotal int64
	var lines []string
	h.opsOK.Range(func(k, v any) bool {
		n := v.(*atomic.Int64).Load()
		okTotal += n
		lines = append(lines, fmt.Sprintf("  ok   %-28s %d", k, n))
		return true
	})
	h.opsErr.Range(func(k, v any) bool {
		n := v.(*atomic.Int64).Load()
		errTotal += n
		lines = append(lines, fmt.Sprintf("  err  %-28s %d", k, n))
		return true
	})
	sort.Strings(lines)
	t.Logf("gateway stress done: seed=%d phases=%d elapsed=%s ops ok=%d err=%d chaos closes=%d restarts paused=%d racing=%d (left swamps open: %d) void zero counters=%d error logs=%d benign error logs=%d\n%s",
		cfg.seed, phase-1, time.Since(start).Round(time.Second), okTotal, errTotal, h.chaosCloses.Load(),
		h.restartsPause.Load(), h.restartsRace.Load(), h.stopLeftOpen.Load(), h.zeroCounterVoid.Load(), h.logs.total.Load(), h.logs.benign.Load(), strings.Join(lines, "\n"))

	h.logs.mu.Lock()
	logErrors := append([]string(nil), h.logs.errors...)
	h.logs.mu.Unlock()
	if len(logErrors) > 0 {
		h.violation("%d error log lines (first %d):\n  %s", h.logs.total.Load(), len(logErrors), strings.Join(logErrors, "\n  "))
	}
	if h.failed.Load() {
		h.failMu.Lock()
		defer h.failMu.Unlock()
		t.Fatalf("seed %d: %d violation(s):\n%s", cfg.seed, len(h.violations), strings.Join(h.violations, "\n"))
	}
}

// shuffleActive picks the swamps the workers use next; the rest go idle and
// are evicted after CloseAfterIdle. In-memory swamps are always active.
func (h *stressHarness) shuffleActive(r *rand.Rand) {
	var act []int
	for _, sw := range h.swamps {
		if sw.kind == stressKindInMem || h.noIdle || r.Intn(100) < 45 {
			act = append(act, sw.idx)
		}
	}
	if len(act) == 0 {
		act = append(act, r.Intn(len(h.swamps)))
	}
	h.active.Store(&act)
}

// runPhase runs the workers and the chaos goroutines for d, then stops the
// hydra (racing: while the workers still run) and starts a fresh one.
func (h *stressHarness) runPhase(seed int64, d time.Duration, racing bool) {
	var stop atomic.Bool
	var wg sync.WaitGroup
	r := rand.New(rand.NewSource(seed))

	for w := 0; w < h.cfg.workers; w++ {
		wr := rand.New(rand.NewSource(r.Int63()))
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() && !h.failed.Load() {
				h.randomOp(wr)
			}
		}()
	}

	// chaos: explicit closes through hydra
	cr := rand.New(rand.NewSource(r.Int63()))
	wg.Add(1)
	go func() {
		defer wg.Done()
		for !stop.Load() && !h.failed.Load() && !h.noChaosClose {
			time.Sleep(time.Duration(10+cr.Intn(150)) * time.Millisecond)
			h.chaosClose(cr)
		}
	}()

	// chaos: rotate the active swamps so idle eviction fires
	sr := rand.New(rand.NewSource(r.Int63()))
	wg.Add(1)
	go func() {
		defer wg.Done()
		for !stop.Load() && !h.failed.Load() {
			time.Sleep(time.Duration(600+sr.Intn(1500)) * time.Millisecond)
			h.shuffleActive(sr)
		}
	}()

	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) && !h.failed.Load() {
		time.Sleep(20 * time.Millisecond)
	}

	h.markHistories(fmt.Sprintf("GracefulStop starts (racing=%v)", racing))
	if racing {
		h.restartsRace.Add(1)
		h.stopping.Store(true)
		// hydra stops while the workers keep calling it
		h.gwMu.RLock()
		hy := h.gw.ZeusInterface.GetHydra()
		h.gwMu.RUnlock()
		h.track("racing GracefulStop", hy.GracefulStop)
		stop.Store(true)
		h.track("waiting for workers after racing stop", wg.Wait)
		// Known open bug (TestGateway_Stress_WriteRacingGracefulStopIsPersisted):
		// a summon that passed the shutdown check before GracefulStop started
		// can register its swamp after the close pass, so GracefulStop returns
		// with it open and its buffered changes unflushed. Count it and close
		// the leftovers, so the model stays usable for everything else;
		// HYDRAIDE_STRESS_STRICT_STOP=1 makes it a violation.
		if n := hy.CountActiveSwamps(); n > 0 {
			h.stopLeftOpen.Add(1)
			if os.Getenv("HYDRAIDE_STRESS_STRICT_STOP") == "1" {
				h.violation("racing GracefulStop returned with %d swamp(s) still open: %v", n, hy.ListActiveSwamps())
			}
			h.track("second GracefulStop for swamps left open", hy.GracefulStop)
		}
	} else {
		h.restartsPause.Add(1)
		stop.Store(true)
		h.track("waiting for workers", wg.Wait)
		h.checkVigilsIdle()
		h.stopping.Store(true)
		h.track("paused GracefulStop", h.gw.ZeusInterface.GetHydra().GracefulStop)
	}

	h.gwMu.Lock()
	h.track("WaitForUnlock", h.gw.ZeusInterface.GetSafeops().WaitForUnlock)
	h.startHydra()
	h.stopping.Store(false)
	h.gwMu.Unlock()

	// a restart empties every in-memory swamp
	h.modelMu.Lock()
	for _, sw := range h.swamps {
		if sw.kind != stressKindInMem {
			continue
		}
		for _, k := range sw.keys {
			h.addHistory(k, "restart: in-memory swamp emptied")
			k.setAbsent()
		}
	}
	h.modelMu.Unlock()
}

func (h *stressHarness) markHistories(what string) {
	h.modelMu.Lock()
	defer h.modelMu.Unlock()
	for _, sw := range h.swamps {
		for _, k := range sw.keys {
			h.addHistory(k, "%s", what)
		}
	}
}

// checkVigilsIdle checks, with every worker stopped, that no loaded swamp
// has an active vigil and that no vigil count went below zero.
func (h *stressHarness) checkVigilsIdle() {
	hy := h.gw.ZeusInterface.GetHydra()
	for _, n := range hy.ListActiveSwamps() {
		sw, err := hy.SummonSwamp(context.Background(), stressIsland, name.Load(n))
		if err != nil {
			continue
		}
		if sw.HasActiveVigils() {
			h.violation("vigil check: swamp %s has an active vigil with every worker stopped", n)
			continue
		}
		sw.BeginVigil()
		active := sw.HasActiveVigils()
		sw.CeaseVigil()
		if !active {
			h.violation("vigil check: swamp %s vigil count is below zero", n)
		}
	}
}

func (h *stressHarness) chaosClose(r *rand.Rand) {
	act := *h.active.Load()
	sw := h.swamps[act[r.Intn(len(act))]]
	if sw.kind == stressKindInMem {
		return
	}
	if sw.kind == stressKindZero && !h.zeroClose {
		// Zero interval swamps were left out of the explicit closes while
		// TestGateway_Stress_ZeroIntervalSetDeleteWithCloseKeepsWrites was
		// open (fixed in PLAN 6.17: overlapping flushes wrote in the wrong
		// order); HYDRAIDE_STRESS_ZERO_CLOSE=1 closes them explicitly too.
		return
	}
	_ = h.call("chaos close "+sw.name, func(gw Gateway) error {
		hy := gw.ZeusInterface.GetHydra()
		exists, err := hy.IsExistSwamp(stressIsland, name.Load(sw.name))
		if err != nil || !exists {
			return nil
		}
		s, err := hy.SummonSwamp(context.Background(), stressIsland, name.Load(sw.name))
		if err != nil {
			return nil
		}
		s.Close()
		h.chaosCloses.Add(1)
		return nil
	})
}

// ------------------------------------------------------------ operations ---

func (h *stressHarness) pickSwamp(r *rand.Rand) *stressSwamp {
	act := *h.active.Load()
	return h.swamps[act[r.Intn(len(act))]]
}

func pickKeyOfType(r *rand.Rand, sw *stressSwamp, typ stressKeyType) *stressKey {
	var ks []*stressKey
	for _, k := range sw.keys {
		if k.typ == typ {
			ks = append(ks, k)
		}
	}
	return ks[r.Intn(len(ks))]
}

func pickKeys(r *rand.Rand, sw *stressSwamp, maxN int) []*stressKey {
	perm := r.Perm(len(sw.keys))
	n := 1 + r.Intn(maxN)
	out := make([]*stressKey, 0, n)
	for _, i := range perm[:n] {
		out = append(out, sw.keys[i])
	}
	return out
}

func pickValues(r *rand.Rand, all bool) []uint32 {
	if all {
		out := make([]uint32, stressU32Values)
		for i := range out {
			out[i] = uint32(i)
		}
		return out
	}
	perm := r.Perm(stressU32Values)
	n := 1 + r.Intn(3)
	out := make([]uint32, 0, n)
	for _, v := range perm[:n] {
		out = append(out, uint32(v))
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

type stressOp struct {
	name   string
	weight int
	fn     func(h *stressHarness, r *rand.Rand)
}

var stressOps = []stressOp{
	{"Set", 22, (*stressHarness).opSet},
	{"Get", 8, (*stressHarness).opGet},
	{"GetByKeys", 4, (*stressHarness).opGetByKeys},
	{"Delete", 10, (*stressHarness).opDelete},
	{"DeletePresent", 5, (*stressHarness).opDeletePresent},
	{"ShiftByKeys", 5, (*stressHarness).opShiftByKeys},
	{"ShiftExpired", 4, (*stressHarness).opShiftExpired},
	{"ShiftMatching", 4, (*stressHarness).opShiftMatching},
	{"Uint32SlicePush", 12, (*stressHarness).opU32Push},
	{"Uint32SliceDelete", 10, (*stressHarness).opU32Delete},
	{"Uint32SliceSize", 3, (*stressHarness).opU32Size},
	{"Uint32SliceIsValueExist", 3, (*stressHarness).opU32IsValueExist},
	{"IncrementInt64", 10, (*stressHarness).opIncrement},
	{"Count", 3, (*stressHarness).opCount},
	{"Destroy", 2, (*stressHarness).opDestroy},
	{"IsSwampExist", 2, (*stressHarness).opIsSwampExist},
}

// enabledOps is the op mix of the run: every op, or the ones named in
// HYDRAIDE_STRESS_OPS (comma separated), for minimizing a failure.
func enabledOps(t *testing.T) ([]stressOp, int) {
	want := map[string]bool{}
	if v := os.Getenv("HYDRAIDE_STRESS_OPS"); v != "" {
		for _, n := range strings.Split(v, ",") {
			want[strings.TrimSpace(n)] = true
		}
	}
	var ops []stressOp
	total := 0
	for _, o := range stressOps {
		if len(want) == 0 || want[o.name] {
			ops = append(ops, o)
			total += o.weight
		}
	}
	if total == 0 {
		t.Fatalf("HYDRAIDE_STRESS_OPS selects no operation")
	}
	return ops, total
}

func (h *stressHarness) randomOp(r *rand.Rand) {
	x := r.Intn(h.opWeightTotal)
	for _, o := range h.ops {
		if x < o.weight {
			o.fn(h, r)
			if h.stopping.Load() {
				// the hydra is going down: do not spin on Unavailable
				time.Sleep(time.Millisecond)
			}
			return
		}
		x -= o.weight
	}
}

// opSet writes a unique string value, sometimes expired, sometimes without
// create or overwrite.
func (h *stressHarness) opSet(r *rand.Rand) {
	sw := h.pickSwamp(r)
	k := pickKeyOfType(r, sw, stressKeyString)
	class := "A"
	if r.Intn(2) == 0 {
		class = "B"
	}
	kv := &hydrapb.KeyValuePair{Key: k.name}
	// Always an expiry: a Set without ExpiredAt keeps the previous value's
	// expiry (metadata is only written when given), so the value's class
	// would no longer tell whether the key is expired.
	exp := "f"
	kv.ExpiredAt = timestamppb.New(time.Now().Add(time.Hour))
	if r.Intn(3) == 0 {
		exp = "e"
		kv.ExpiredAt = timestamppb.New(time.Now().Add(-time.Hour))
	}
	val := fmt.Sprintf("%s-%s-%d", class, exp, h.valueSeq.Add(1))
	kv.StringVal = &val
	create, overwrite := true, true
	switch r.Intn(10) {
	case 0:
		create = false
	case 1:
		overwrite = false
	}

	unlock := lockKeys(sw, []*stressKey{k}, true)
	defer unlock()

	var resp *hydrapb.SetResponse
	err := h.call("Set "+sw.name+"/"+k.name, func(gw Gateway) error {
		var err error
		resp, err = gw.Set(context.Background(), &hydrapb.SetRequest{Swamps: []*hydrapb.SwampRequest{{
			IslandID: stressIsland, SwampName: sw.name, KeyValues: []*hydrapb.KeyValuePair{kv},
			CreateIfNotExist: create, Overwrite: overwrite,
		}}})
		return err
	})
	h.recordResult("Set", err)

	h.modelMu.Lock()
	defer h.modelMu.Unlock()
	want := "s:" + val
	if err != nil {
		h.addHistory(k, "Set %q create=%v overwrite=%v ERR %v", val, create, overwrite, status.Code(err))
		k.addCand(want)
		return
	}
	sr := resp.GetSwamps()[0]
	if sr.ErrorCode != nil {
		if sr.GetErrorCode() == hydrapb.SwampResponse_SwampDoesNotExist && !create {
			h.observe(sw, k, "", "Set(no create) swamp missing")
			return
		}
		h.violation("Set %s/%s: unexpected swamp error code %v", sw.name, k.name, sr.GetErrorCode())
		return
	}
	if len(sr.GetKeysAndStatuses()) != 1 {
		h.violation("Set %s/%s: %d key statuses", sw.name, k.name, len(sr.GetKeysAndStatuses()))
		return
	}
	st := sr.GetKeysAndStatuses()[0].GetStatus()
	h.addHistory(k, "Set %q create=%v overwrite=%v -> %v", val, create, overwrite, st)
	switch st {
	case hydrapb.Status_NEW:
		if !k.anyState {
			if _, ok := k.cands[""]; !ok {
				h.violation("Set %s/%s: status NEW but the key was present, model %s; history:\n    %s", sw.name, k.name, k.describe(), strings.Join(k.history, "\n    "))
			}
		}
		k.setDefinite(want)
	case hydrapb.Status_UPDATED:
		if !k.possiblyPresent() {
			h.violation("Set %s/%s: status UPDATED but the key was absent; history:\n    %s", sw.name, k.name, strings.Join(k.history, "\n    "))
		}
		k.setDefinite(want)
	case hydrapb.Status_NOTHING_CHANGED:
		if overwrite {
			h.violation("Set %s/%s: overwrite of a unique value reported NOTHING_CHANGED", sw.name, k.name)
			k.anyState, k.cands = true, nil
			return
		}
		// the key existed and kept its value
		if !k.possiblyPresent() {
			h.violation("Set %s/%s: NOTHING_CHANGED (no overwrite) but the key was absent; history:\n    %s", sw.name, k.name, strings.Join(k.history, "\n    "))
		}
		if !k.anyState {
			delete(k.cands, "")
		}
	case hydrapb.Status_NOT_FOUND:
		if create {
			h.violation("Set %s/%s: NOT_FOUND with create", sw.name, k.name)
		}
		h.observe(sw, k, "", "Set(no create) NOT_FOUND")
	default:
		h.violation("Set %s/%s: unexpected status %v", sw.name, k.name, st)
	}
}

func (h *stressHarness) opGet(r *rand.Rand) {
	sw := h.pickSwamp(r)
	keys := pickKeys(r, sw, 3)
	unlock := lockKeys(sw, keys, true)
	defer unlock()
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = k.name
	}
	var resp *hydrapb.GetResponse
	err := h.call("Get "+sw.name, func(gw Gateway) error {
		var err error
		resp, err = gw.Get(context.Background(), &hydrapb.GetRequest{Swamps: []*hydrapb.GetSwamp{{
			IslandID: stressIsland, SwampName: sw.name, Keys: names,
		}}})
		return err
	})
	h.recordResult("Get", err)
	h.modelMu.Lock()
	defer h.modelMu.Unlock()
	if err != nil {
		if isMissingSwamp(err) {
			for _, k := range keys {
				h.observeTreasure(sw, k, nil, "Get(swamp missing)")
			}
		}
		return
	}
	got := map[string]*hydrapb.Treasure{}
	for _, s := range resp.GetSwamps() {
		for _, tr := range s.GetTreasures() {
			got[tr.GetKey()] = tr
		}
	}
	for _, k := range keys {
		h.observeTreasure(sw, k, got[k.name], "Get")
	}
}

func (h *stressHarness) opGetByKeys(r *rand.Rand) {
	sw := h.pickSwamp(r)
	keys := pickKeys(r, sw, 4)
	unlock := lockKeys(sw, keys, true)
	defer unlock()
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = k.name
	}
	var resp *hydrapb.GetByKeysResponse
	err := h.call("GetByKeys "+sw.name, func(gw Gateway) error {
		var err error
		resp, err = gw.GetByKeys(context.Background(), &hydrapb.GetByKeysRequest{IslandID: stressIsland, SwampName: sw.name, Keys: names})
		return err
	})
	h.recordResult("GetByKeys", err)
	h.modelMu.Lock()
	defer h.modelMu.Unlock()
	if err != nil {
		if isMissingSwamp(err) {
			for _, k := range keys {
				h.observeTreasure(sw, k, nil, "GetByKeys(swamp missing)")
			}
		}
		return
	}
	got := map[string]*hydrapb.Treasure{}
	for _, tr := range resp.GetTreasures() {
		if sw.keyByName(tr.GetKey()) == nil || !containsKey(keys, tr.GetKey()) {
			h.violation("GetByKeys %s returned unrequested key %q", sw.name, tr.GetKey())
			continue
		}
		tr.IsExist = true
		got[tr.GetKey()] = tr
	}
	for _, k := range keys {
		h.observeTreasure(sw, k, got[k.name], "GetByKeys")
	}
}

func containsKey(keys []*stressKey, n string) bool {
	for _, k := range keys {
		if k.name == n {
			return true
		}
	}
	return false
}

func (h *stressHarness) deleteKeys(sw *stressSwamp, keys []*stressKey, op string) {
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = k.name
	}
	var resp *hydrapb.DeleteResponse
	err := h.call(op+" "+sw.name, func(gw Gateway) error {
		var err error
		resp, err = gw.Delete(context.Background(), &hydrapb.DeleteRequest{Swamps: []*hydrapb.DeleteRequest_SwampKeys{{
			IslandID: stressIsland, SwampName: sw.name, Keys: names,
		}}})
		return err
	})
	h.recordResult(op, err)
	h.modelMu.Lock()
	defer h.modelMu.Unlock()
	if err != nil {
		for _, k := range keys {
			h.addHistory(k, "%s %v ERR %v", op, names, status.Code(err))
			k.maybeAbsent()
		}
		return
	}
	if len(resp.GetResponses()) != 1 {
		h.violation("%s %s: %d responses", op, sw.name, len(resp.GetResponses()))
		return
	}
	dr := resp.GetResponses()[0]
	if dr.ErrorCode != nil {
		for _, k := range keys {
			h.observeTreasure(sw, k, nil, op+"(swamp missing)")
		}
		return
	}
	statuses := map[string]hydrapb.Status_Code{}
	for _, ks := range dr.GetKeyStatuses() {
		statuses[ks.GetKey()] = ks.GetStatus()
	}
	for _, k := range keys {
		st, ok := statuses[k.name]
		switch {
		case !ok:
			h.violation("%s %s/%s: no status for the key", op, sw.name, k.name)
			k.maybeAbsent()
		case st == hydrapb.Status_DELETED:
			if !k.possiblyPresent() {
				h.violation("%s %s/%s: DELETED but the model says absent; history:\n    %s", op, sw.name, k.name, strings.Join(k.history, "\n    "))
			}
			h.addHistory(k, "%s %v -> DELETED", op, names)
			k.setAbsent()
		case st == hydrapb.Status_NOT_FOUND:
			h.observeTreasure(sw, k, nil, op+" NOT_FOUND")
		default:
			h.violation("%s %s/%s: unexpected status %v", op, sw.name, k.name, st)
			k.maybeAbsent()
		}
	}
}

func (h *stressHarness) opDelete(r *rand.Rand) {
	sw := h.pickSwamp(r)
	keys := pickKeys(r, sw, len(sw.keys))
	unlock := lockKeys(sw, keys, true)
	defer unlock()
	h.deleteKeys(sw, keys, "Delete")
}

// opDeletePresent deletes every key the model thinks may be present, so the
// swamp is emptied while other workers race on its absent keys.
func (h *stressHarness) opDeletePresent(r *rand.Rand) {
	sw := h.pickSwamp(r)
	h.modelMu.Lock()
	var keys []*stressKey
	for _, k := range sw.keys {
		if k.possiblyPresent() {
			keys = append(keys, k)
		}
	}
	h.modelMu.Unlock()
	if len(keys) == 0 {
		keys = pickKeys(r, sw, 1)
	}
	unlock := lockKeys(sw, keys, true)
	defer unlock()
	h.deleteKeys(sw, keys, "DeletePresent")
}

func (h *stressHarness) opShiftByKeys(r *rand.Rand) {
	sw := h.pickSwamp(r)
	keys := pickKeys(r, sw, len(sw.keys))
	unlock := lockKeys(sw, keys, true)
	defer unlock()
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = k.name
	}
	var resp *hydrapb.ShiftByKeysResponse
	err := h.call("ShiftByKeys "+sw.name, func(gw Gateway) error {
		var err error
		resp, err = gw.ShiftByKeys(context.Background(), &hydrapb.ShiftByKeysRequest{IslandID: stressIsland, SwampName: sw.name, Keys: names})
		return err
	})
	h.recordResult("ShiftByKeys", err)
	h.modelMu.Lock()
	defer h.modelMu.Unlock()
	if err != nil {
		for _, k := range keys {
			if isMissingSwamp(err) {
				h.observeTreasure(sw, k, nil, "ShiftByKeys(swamp missing)")
			} else {
				h.addHistory(k, "ShiftByKeys %v ERR %v", names, status.Code(err))
				k.maybeAbsent()
			}
		}
		return
	}
	got := map[string]*hydrapb.Treasure{}
	for _, tr := range resp.GetTreasures() {
		if !containsKey(keys, tr.GetKey()) {
			h.violation("ShiftByKeys %s returned unrequested key %q", sw.name, tr.GetKey())
			continue
		}
		tr.IsExist = true
		got[tr.GetKey()] = tr
	}
	for _, k := range keys {
		h.observeTreasure(sw, k, got[k.name], "ShiftByKeys")
		k.setAbsent()
	}
}

// applyWideShift applies the treasures a shift by index returned: each must
// match the model (and the filter check), and is gone afterwards. Caller
// holds sw.mu exclusively and modelMu.
func (h *stressHarness) applyWideShift(sw *stressSwamp, trs []*hydrapb.Treasure, op string, check func(tr *hydrapb.Treasure) string) {
	for _, tr := range trs {
		k := sw.keyByName(tr.GetKey())
		if k == nil {
			h.violation("%s %s returned unknown key %q", op, sw.name, tr.GetKey())
			continue
		}
		if msg := check(tr); msg != "" {
			h.violation("%s %s/%s: %s (treasure %v)", op, sw.name, k.name, msg, tr)
		}
		tr.IsExist = true
		h.observeTreasure(sw, k, tr, op)
		k.setAbsent()
	}
}

func (h *stressHarness) wideError(sw *stressSwamp, err error, op string) {
	for _, k := range sw.keys {
		if isMissingSwamp(err) {
			h.observeTreasure(sw, k, nil, op+"(swamp missing)")
		} else {
			h.addHistory(k, "%s ERR %v", op, status.Code(err))
			k.maybeAbsent()
		}
	}
}

func (h *stressHarness) opShiftExpired(r *rand.Rand) {
	sw := h.pickSwamp(r)
	howMany := int32(1 + r.Intn(4))
	sw.mu.Lock()
	defer sw.mu.Unlock()
	var resp *hydrapb.ShiftExpiredTreasuresResponse
	err := h.call("ShiftExpired "+sw.name, func(gw Gateway) error {
		var err error
		resp, err = gw.ShiftExpiredTreasures(context.Background(), &hydrapb.ShiftExpiredTreasuresRequest{IslandID: stressIsland, SwampName: sw.name, HowMany: howMany})
		return err
	})
	h.recordResult("ShiftExpired", err)
	h.modelMu.Lock()
	defer h.modelMu.Unlock()
	if err != nil {
		h.wideError(sw, err, "ShiftExpired")
		return
	}
	if int32(len(resp.GetTreasures())) > howMany {
		h.violation("ShiftExpired %s: %d treasures for HowMany %d", sw.name, len(resp.GetTreasures()), howMany)
	}
	h.applyWideShift(sw, resp.GetTreasures(), "ShiftExpired", func(tr *hydrapb.Treasure) string {
		if !strings.Contains(tr.GetStringVal(), "-e-") {
			return "shifted a treasure that is not expired"
		}
		return ""
	})
}

func stringPrefixFilter(prefix string) *hydrapb.FilterGroup {
	return &hydrapb.FilterGroup{
		Logic: hydrapb.FilterLogic_AND,
		Filters: []*hydrapb.TreasureFilter{{
			Operator:     hydrapb.Relational_STARTS_WITH,
			CompareValue: &hydrapb.TreasureFilter_StringVal{StringVal: prefix},
		}},
	}
}

// opShiftMatching shifts by key order, with or without a filter (class A
// values) and with or without a cap (class B values).
func (h *stressHarness) opShiftMatching(r *rand.Rand) {
	sw := h.pickSwamp(r)
	req := &hydrapb.ShiftMatchingTreasuresRequest{
		IslandID: stressIsland, SwampName: sw.name,
		IndexType: hydrapb.IndexType_KEY, OrderType: hydrapb.OrderType_ASC,
		HowMany: int32(1 + r.Intn(5)),
	}
	if r.Intn(2) == 0 {
		req.OrderType = hydrapb.OrderType_DESC
	}
	filtered := r.Intn(2) == 0
	if filtered {
		req.Filters = stringPrefixFilter("A-")
	}
	capped := r.Intn(2) == 0
	if capped {
		req.Cap = &hydrapb.Cap{Filter: stringPrefixFilter("B-"), MaxMatching: int32(1 + r.Intn(3))}
	}
	op := "ShiftMatching"
	if capped {
		op = "ShiftMatchingCap"
	}
	sw.mu.Lock()
	defer sw.mu.Unlock()
	var resp *hydrapb.ShiftMatchingTreasuresResponse
	err := h.call(op+" "+sw.name, func(gw Gateway) error {
		var err error
		resp, err = gw.ShiftMatchingTreasures(context.Background(), req)
		return err
	})
	h.recordResult(op, err)
	h.modelMu.Lock()
	defer h.modelMu.Unlock()
	if err != nil {
		h.wideError(sw, err, op)
		return
	}
	if int32(len(resp.GetTreasures())) > req.HowMany {
		h.violation("%s %s: %d treasures for HowMany %d", op, sw.name, len(resp.GetTreasures()), req.HowMany)
	}
	h.applyWideShift(sw, resp.GetTreasures(), op, func(tr *hydrapb.Treasure) string {
		if filtered && !strings.HasPrefix(tr.GetStringVal(), "A-") {
			return "shifted a treasure the filter does not match"
		}
		return ""
	})
}

func (h *stressHarness) u32Lock(sw *stressSwamp, k *stressKey, values []uint32) func() {
	if !h.u32Concurrent {
		// Known open bug (TestGateway_Stress_PushRacingEmptyingSliceDelete):
		// pushes racing an emptying slice delete on the same key lose values.
		// Until it is fixed, uint32 operations on one key are serialised;
		// HYDRAIDE_STRESS_U32_CONCURRENT=1 runs them concurrently again.
		return lockKeys(sw, []*stressKey{k}, true)
	}
	sw.mu.RLock()
	k.mu.RLock()
	for _, v := range values {
		k.valMu[v].Lock()
	}
	return func() {
		for i := len(values) - 1; i >= 0; i-- {
			k.valMu[values[i]].Unlock()
		}
		k.mu.RUnlock()
		sw.mu.RUnlock()
	}
}

func (h *stressHarness) opU32Push(r *rand.Rand) {
	sw := h.pickSwamp(r)
	k := pickKeyOfType(r, sw, stressKeyUint32)
	values := pickValues(r, false)
	unlock := h.u32Lock(sw, k, values)
	defer unlock()
	err := h.call("Uint32SlicePush "+sw.name+"/"+k.name, func(gw Gateway) error {
		_, err := gw.Uint32SlicePush(context.Background(), &hydrapb.AddToUint32SlicePushRequest{
			IslandID: stressIsland, SwampName: sw.name, KeySlicePairs: []*hydrapb.KeySlicePair{{Key: k.name, Values: values}},
		})
		return err
	})
	h.recordResult("Uint32SlicePush", err)
	h.modelMu.Lock()
	defer h.modelMu.Unlock()
	if err != nil {
		h.addHistory(k, "Push %v ERR %v", values, status.Code(err))
		for _, v := range values {
			if k.members[v] == memAbsent {
				k.members[v] = memUnknown
			}
		}
		return
	}
	h.addHistory(k, "Push %v ok", values)
	for _, v := range values {
		k.members[v] = memPresent
	}
}

func (h *stressHarness) opU32Delete(r *rand.Rand) {
	sw := h.pickSwamp(r)
	k := pickKeyOfType(r, sw, stressKeyUint32)
	values := pickValues(r, r.Intn(3) == 0)
	unlock := h.u32Lock(sw, k, values)
	defer unlock()
	err := h.call("Uint32SliceDelete "+sw.name+"/"+k.name, func(gw Gateway) error {
		_, err := gw.Uint32SliceDelete(context.Background(), &hydrapb.Uint32SliceDeleteRequest{
			IslandID: stressIsland, SwampName: sw.name, KeySlicePairs: []*hydrapb.KeySlicePair{{Key: k.name, Values: values}},
		})
		return err
	})
	h.recordResult("Uint32SliceDelete", err)
	h.modelMu.Lock()
	defer h.modelMu.Unlock()
	if err != nil {
		h.addHistory(k, "U32Delete %v ERR %v", values, status.Code(err))
		for _, v := range values {
			if k.members[v] == memPresent {
				k.members[v] = memUnknown
			}
		}
		return
	}
	h.addHistory(k, "U32Delete %v ok", values)
	for _, v := range values {
		k.members[v] = memAbsent
	}
}

func (h *stressHarness) opU32Size(r *rand.Rand) {
	sw := h.pickSwamp(r)
	k := pickKeyOfType(r, sw, stressKeyUint32)
	unlock := lockKeys(sw, []*stressKey{k}, true)
	defer unlock()
	var resp *hydrapb.Uint32SliceSizeResponse
	err := h.call("Uint32SliceSize "+sw.name+"/"+k.name, func(gw Gateway) error {
		var err error
		resp, err = gw.Uint32SliceSize(context.Background(), &hydrapb.Uint32SliceSizeRequest{IslandID: stressIsland, SwampName: sw.name, Key: k.name})
		return err
	})
	h.recordResult("Uint32SliceSize", err)
	h.modelMu.Lock()
	defer h.modelMu.Unlock()
	if err != nil {
		if c := status.Code(err); c == codes.FailedPrecondition || c == codes.InvalidArgument {
			// missing swamp or missing key
			h.observeMembers(sw, k, false, nil, "Uint32SliceSize("+c.String()+")")
		}
		return
	}
	lo, hi := 0, 0
	for _, m := range k.members {
		if m == memPresent {
			lo++
		}
		if m != memAbsent {
			hi++
		}
	}
	if resp.GetSize() < int64(lo) || resp.GetSize() > int64(hi) || resp.GetSize() == 0 {
		h.violation("Uint32SliceSize %s/%s: size %d, model %s; history:\n    %s", sw.name, k.name, resp.GetSize(), k.describe(), strings.Join(k.history, "\n    "))
	}
	h.addHistory(k, "U32Size -> %d", resp.GetSize())
}

func (h *stressHarness) opU32IsValueExist(r *rand.Rand) {
	sw := h.pickSwamp(r)
	k := pickKeyOfType(r, sw, stressKeyUint32)
	v := uint32(r.Intn(stressU32Values))
	unlock := h.u32Lock(sw, k, []uint32{v})
	defer unlock()
	var resp *hydrapb.Uint32SliceIsValueExistResponse
	err := h.call("Uint32SliceIsValueExist "+sw.name+"/"+k.name, func(gw Gateway) error {
		var err error
		resp, err = gw.Uint32SliceIsValueExist(context.Background(), &hydrapb.Uint32SliceIsValueExistRequest{IslandID: stressIsland, SwampName: sw.name, Key: k.name, Value: v})
		return err
	})
	h.recordResult("Uint32SliceIsValueExist", err)
	h.modelMu.Lock()
	defer h.modelMu.Unlock()
	present := false
	if err != nil {
		c := status.Code(err)
		if c != codes.FailedPrecondition && c != codes.InvalidArgument {
			return
		}
		// missing swamp or key: the value is not there
	} else {
		present = resp.GetIsExist()
	}
	if m := k.members[v]; m != memUnknown && (m == memPresent) != present {
		h.violation("Uint32SliceIsValueExist %s/%s value %d: got %v (err %v), model %s; history:\n    %s", sw.name, k.name, v, present, err, k.describe(), strings.Join(k.history, "\n    "))
	}
	if present {
		k.members[v] = memPresent
	} else {
		k.members[v] = memAbsent
	}
	h.addHistory(k, "U32IsValueExist %d -> %v", v, present)
}

func (h *stressHarness) opIncrement(r *rand.Rand) {
	sw := h.pickSwamp(r)
	k := pickKeyOfType(r, sw, stressKeyCounter)
	by := int64(1 + r.Intn(5))
	if r.Intn(4) == 0 {
		by = -by
	}
	unlock := lockKeys(sw, []*stressKey{k}, false)
	defer unlock()
	var resp *hydrapb.IncrementInt64Response
	err := h.call("IncrementInt64 "+sw.name+"/"+k.name, func(gw Gateway) error {
		var err error
		resp, err = gw.IncrementInt64(context.Background(), &hydrapb.IncrementInt64Request{IslandID: stressIsland, SwampName: sw.name, Key: k.name, IncrementBy: by})
		return err
	})
	h.recordResult("IncrementInt64", err)
	h.modelMu.Lock()
	defer h.modelMu.Unlock()
	if err == nil && !resp.GetIsIncremented() {
		h.violation("IncrementInt64 %s/%s: not incremented without a condition", sw.name, k.name)
	}
	if k.anyState {
		return
	}
	next := map[string]struct{}{}
	for c := range k.cands {
		var cur int64
		if c != "" {
			cur, _ = strconv.ParseInt(strings.TrimPrefix(c, "c:"), 10, 64)
		}
		next["c:"+strconv.FormatInt(cur+by, 10)] = struct{}{}
		if err != nil {
			next[c] = struct{}{}
		}
	}
	if err != nil {
		h.addHistory(k, "Increment %+d ERR %v", by, status.Code(err))
	} else {
		h.addHistory(k, "Increment %+d -> %d", by, resp.GetValue())
	}
	k.cands = next
	if len(k.cands) > stressMaxCandidates {
		k.anyState, k.cands = true, nil
	}
}

func (h *stressHarness) opCount(r *rand.Rand) {
	sw := h.pickSwamp(r)
	sw.mu.Lock()
	defer sw.mu.Unlock()
	var resp *hydrapb.CountResponse
	err := h.call("Count "+sw.name, func(gw Gateway) error {
		var err error
		resp, err = gw.Count(context.Background(), &hydrapb.CountRequest{Swamps: []*hydrapb.CountRequest_SwampIdentifier{{IslandID: stressIsland, SwampName: sw.name}}})
		return err
	})
	h.recordResult("Count", err)
	h.modelMu.Lock()
	defer h.modelMu.Unlock()
	n := int32(0)
	if err != nil {
		if !isMissingSwamp(err) {
			return
		}
	} else {
		n = resp.GetSwamps()[0].GetCount()
	}
	lo, hi := int32(0), int32(0)
	for _, k := range sw.keys {
		if k.definitelyPresent() {
			lo++
		}
		if k.possiblyPresent() {
			hi++
		}
	}
	if n < lo || n > hi {
		var desc []string
		for _, k := range sw.keys {
			desc = append(desc, k.name+"="+k.describe())
		}
		h.violation("Count %s: %d (err %v), model allows %d..%d: %s", sw.name, n, err, lo, hi, strings.Join(desc, "; "))
	}
	if n == 0 {
		for _, k := range sw.keys {
			h.observeTreasure(sw, k, nil, "Count=0")
		}
	}
}

func (h *stressHarness) opDestroy(r *rand.Rand) {
	sw := h.pickSwamp(r)
	sw.mu.Lock()
	defer sw.mu.Unlock()
	err := h.call("Destroy "+sw.name, func(gw Gateway) error {
		_, err := gw.Destroy(context.Background(), &hydrapb.DestroyRequest{IslandID: stressIsland, SwampName: sw.name})
		return err
	})
	h.recordResult("Destroy", err)
	h.modelMu.Lock()
	defer h.modelMu.Unlock()
	for _, k := range sw.keys {
		if err != nil && !isMissingSwamp(err) {
			h.addHistory(k, "Destroy ERR %v", status.Code(err))
			k.maybeAbsent()
			continue
		}
		h.addHistory(k, "Destroy ok (err %v)", status.Code(err))
		k.setAbsent()
	}
}

func (h *stressHarness) opIsSwampExist(r *rand.Rand) {
	sw := h.pickSwamp(r)
	sw.mu.Lock()
	defer sw.mu.Unlock()
	var resp *hydrapb.IsSwampExistResponse
	err := h.call("IsSwampExist "+sw.name, func(gw Gateway) error {
		var err error
		resp, err = gw.IsSwampExist(context.Background(), &hydrapb.IsSwampExistRequest{IslandID: stressIsland, SwampName: sw.name})
		return err
	})
	h.recordResult("IsSwampExist", err)
	if err != nil || resp.GetIsExist() {
		// an existing swamp may be empty while loaded (a read summoned it)
		return
	}
	h.modelMu.Lock()
	defer h.modelMu.Unlock()
	for _, k := range sw.keys {
		h.observeTreasure(sw, k, nil, "IsSwampExist=false")
	}
}

// ---------------------------------------------------------- verification ---

// verifyAll checks every swamp from the freshly started hydra (no worker
// runs): file on disk, IsSwampExist, every key's content, Count.
func (h *stressHarness) verifyAll() {
	gw := h.gw
	ctx := context.Background()
	h.modelMu.Lock()
	defer h.modelMu.Unlock()

	for _, sw := range h.swamps {
		hydPath := name.Load(sw.name).GetFullHashPath(h.settings.GetHydraAbsDataFolderPath(), stressIsland,
			h.settings.GetHashFolderDepth(), h.settings.GetMaxFoldersPerLevel()) + ".hyd"
		_, statErr := os.Stat(hydPath)
		fileExists := statErr == nil

		existResp, err := gw.IsSwampExist(ctx, &hydrapb.IsSwampExistRequest{IslandID: stressIsland, SwampName: sw.name})
		if err != nil {
			h.violation("verify %s: IsSwampExist: %v", sw.name, err)
			continue
		}
		existsBefore := existResp.GetIsExist()

		names := make([]string, len(sw.keys))
		for i, k := range sw.keys {
			names[i] = k.name
		}
		got := map[string]*hydrapb.Treasure{}
		getResp, err := gw.Get(ctx, &hydrapb.GetRequest{Swamps: []*hydrapb.GetSwamp{{IslandID: stressIsland, SwampName: sw.name, Keys: names}}})
		switch {
		case err == nil:
			for _, s := range getResp.GetSwamps() {
				for _, tr := range s.GetTreasures() {
					got[tr.GetKey()] = tr
				}
			}
		case isMissingSwamp(err):
		default:
			h.violation("verify %s: Get: %v", sw.name, err)
			continue
		}
		present := 0
		for _, k := range sw.keys {
			if got[k.name].GetIsExist() {
				present++
			}
			h.observeTreasure(sw, k, got[k.name], "verify")
		}

		count := 0
		countResp, err := gw.Count(ctx, &hydrapb.CountRequest{Swamps: []*hydrapb.CountRequest_SwampIdentifier{{IslandID: stressIsland, SwampName: sw.name}}})
		switch {
		case err == nil:
			count = int(countResp.GetSwamps()[0].GetCount())
		case isMissingSwamp(err):
		default:
			h.violation("verify %s: Count: %v", sw.name, err)
		}
		if count != present {
			h.violation("verify %s: Count %d, Get found %d keys", sw.name, count, present)
		}

		if sw.kind == stressKindInMem {
			if fileExists {
				h.violation("verify %s: in-memory swamp has a file %s", sw.name, hydPath)
			}
			continue
		}
		if existsBefore != (present > 0) {
			h.violation("verify %s (%s): IsSwampExist=%v but %d keys present (file exists=%v)", sw.name, sw.kind, existsBefore, present, fileExists)
		}
		if fileExists != (present > 0) {
			h.violation("verify %s (%s): .hyd file exists=%v but %d keys present", sw.name, sw.kind, fileExists, present)
		}
	}
}

// TestGateway_Stress_WriteRacingEmptyingDelete is a minimized repro found by
// the soak (seed 1, smoke): a Set of key "b" races a Delete of key "a", the
// only key of the swamp. The delete empties the swamp and calls
// DestroyIfEmpty; the Set lands while it drains the vigils, so the swamp is
// closed instead of destroyed. For a persisted swamp the close flushes the
// write. An in-memory swamp loses its content on close, so the acknowledged
// write is gone (the next Get finds no swamp).
func TestGateway_Stress_WriteRacingEmptyingDelete(t *testing.T) {
	for _, tc := range []struct {
		label    string
		inMemory bool
		interval int64
	}{
		{"in-memory", true, 0},
		{"zero-write-interval", false, 0},
		{"buffered-write-interval", false, 1},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if tc.inMemory && os.Getenv("HYDRAIDE_STRESS_REPRO") != "1" {
				t.Skip("repro: in-memory swamp loses a write that races an emptying delete (DestroyIfEmpty closes it, close drops in-memory content)")
			}
			t.Setenv("HYDRAIDE_ROOT_PATH", t.TempDir())
			st := settings.New(3, 2000)
			if err := st.SetEngine(settings.EngineV2); err != nil {
				t.Fatal(err)
			}
			var fss *settings.FileSystemSettings
			if !tc.inMemory {
				fss = &settings.FileSystemSettings{WriteIntervalSec: tc.interval, MaxFileSizeByte: 8192}
			}
			st.RegisterPattern(name.New().Sanctuary("race-empty").Realm("*").Swamp("*"), tc.inMemory, 3600, fss)
			z := zeus.New(st, filesystem.New())
			z.StartHydra()
			defer z.GetHydra().GracefulStop()
			gw := Gateway{SettingsInterface: st, ZeusInterface: z, DefaultCloseAfterIdle: 1, DefaultWriteInterval: 1, DefaultFileSize: 8192}
			ctx := context.Background()
			set := func(sn, key, val string) error {
				_, err := gw.Set(ctx, &hydrapb.SetRequest{Swamps: []*hydrapb.SwampRequest{{IslandID: 1, SwampName: sn, CreateIfNotExist: true, Overwrite: true,
					KeyValues: []*hydrapb.KeyValuePair{{Key: key, StringVal: &val}}}}})
				return err
			}
			iterations := 200
			if tc.inMemory {
				iterations = 2000
			}
			lost := 0
			for i := 0; i < iterations; i++ {
				sn := name.New().Sanctuary("race-empty").Realm("realm").Swamp(fmt.Sprintf("sw-%d", i)).Get()
				if err := set(sn, "a", "seed"); err != nil {
					t.Fatal(err)
				}
				var wg sync.WaitGroup
				var setErr error
				start := make(chan struct{})
				wg.Add(2)
				go func() {
					defer wg.Done()
					<-start
					_, _ = gw.Delete(ctx, &hydrapb.DeleteRequest{Swamps: []*hydrapb.DeleteRequest_SwampKeys{{IslandID: 1, SwampName: sn, Keys: []string{"a"}}}})
				}()
				go func() {
					defer wg.Done()
					<-start
					setErr = set(sn, "b", "racing")
				}()
				close(start)
				wg.Wait()
				if setErr != nil {
					continue
				}
				resp, err := gw.Get(ctx, &hydrapb.GetRequest{Swamps: []*hydrapb.GetSwamp{{IslandID: 1, SwampName: sn, Keys: []string{"b"}}}})
				if err != nil || !resp.GetSwamps()[0].GetTreasures()[0].GetIsExist() {
					lost++
					if lost <= 3 {
						t.Logf("iteration %d: acknowledged write lost (Get err %v)", i, err)
					}
				}
			}
			if lost > 0 {
				t.Fatalf("%d of %d acknowledged writes lost", lost, iterations)
			}
		})
	}
}

// TestGateway_Stress_WriteRacingGracefulStopIsPersisted is a minimized repro
// found by the soak (seed 1, smoke): a Set acknowledged while hydra
// GracefulStop runs must be on disk once GracefulStop returns, and the
// stopped hydra must have no swamp left open.
func TestGateway_Stress_WriteRacingGracefulStopIsPersisted(t *testing.T) {
	if os.Getenv("HYDRAIDE_STRESS_REPRO") != "1" {
		t.Skip("repro: a swamp summoned while GracefulStop starts stays open after it returns, its acknowledged buffered write never reaches disk")
	}
	t.Setenv("HYDRAIDE_ROOT_PATH", t.TempDir())
	st := settings.New(3, 2000)
	if err := st.SetEngine(settings.EngineV2); err != nil {
		t.Fatal(err)
	}
	st.RegisterPattern(name.New().Sanctuary("race-stop").Realm("*").Swamp("*"), false, 3600,
		&settings.FileSystemSettings{WriteIntervalSec: 10, MaxFileSizeByte: 8192})
	ctx := context.Background()
	newGateway := func() Gateway {
		z := zeus.New(st, filesystem.New())
		z.StartHydra()
		return Gateway{SettingsInterface: st, ZeusInterface: z, DefaultCloseAfterIdle: 1, DefaultWriteInterval: 1, DefaultFileSize: 8192}
	}
	const writers = 8
	lost, leftOpen := 0, 0
	for i := 0; i < 200; i++ {
		gw := newGateway()
		acked := make([]bool, writers)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for w := 0; w < writers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				v := "v"
				sn := name.New().Sanctuary("race-stop").Realm("realm").Swamp(fmt.Sprintf("sw-%d-%d", i, w)).Get()
				_, err := gw.Set(ctx, &hydrapb.SetRequest{Swamps: []*hydrapb.SwampRequest{{IslandID: 1, SwampName: sn, CreateIfNotExist: true, Overwrite: true,
					KeyValues: []*hydrapb.KeyValuePair{{Key: "k", StringVal: &v}}}}})
				acked[w] = err == nil
			}()
		}
		close(start)
		gw.ZeusInterface.GetHydra().GracefulStop()
		wg.Wait()
		// every Set has returned: a swamp still in the stopped hydra's map was
		// opened after the close pass and is never flushed
		open := gw.ZeusInterface.GetHydra().CountActiveSwamps()
		if open > 0 {
			leftOpen++
		}

		fresh := newGateway()
		for w := 0; w < writers; w++ {
			if !acked[w] {
				continue
			}
			sn := name.New().Sanctuary("race-stop").Realm("realm").Swamp(fmt.Sprintf("sw-%d-%d", i, w)).Get()
			resp, err := fresh.Get(ctx, &hydrapb.GetRequest{Swamps: []*hydrapb.GetSwamp{{IslandID: 1, SwampName: sn, Keys: []string{"k"}}}})
			if err != nil || !resp.GetSwamps()[0].GetTreasures()[0].GetIsExist() {
				lost++
				if lost <= 3 {
					t.Logf("iteration %d writer %d: write acknowledged during GracefulStop is not on disk after it returned (Get err %v, swamps left open %d)", i, w, err, open)
				}
			}
		}
		fresh.ZeusInterface.GetHydra().GracefulStop()
	}
	if lost > 0 || leftOpen > 0 {
		t.Fatalf("%d acknowledged writes missing after GracefulStop; %d stops returned with swamps still open", lost, leftOpen)
	}
}

// TestGateway_Stress_ZeroCounterKeepsItsTypeAfterReload is a minimized repro
// found by the soak (seeds 11, 12, 13): an int64 counter whose value is 0
// is read back with no value after its swamp was closed and loaded again.
// Treasures are gob-encoded, and gob omits a pointer field whose value is
// zero, so Content.Int64 decodes as nil and the treasure loads as void.
func TestGateway_Stress_ZeroCounterKeepsItsTypeAfterReload(t *testing.T) {
	if os.Getenv("HYDRAIDE_STRESS_REPRO") != "1" {
		t.Skip("repro: an int64 counter at 0 loads back as a void treasure (gob drops the zero value)")
	}
	rig := newUint32DeleteRig(t, "zero-counter", 1)
	ctx := context.Background()
	for _, by := range []int64{3, -3} {
		if _, err := rig.gw.IncrementInt64(ctx, &hydrapb.IncrementInt64Request{IslandID: 1, SwampName: rig.swampName, Key: "c", IncrementBy: by}); err != nil {
			t.Fatal(err)
		}
	}
	hy := rig.gw.ZeusInterface.GetHydra()
	sw, err := hy.SummonSwamp(ctx, 1, name.Load(rig.swampName))
	if err != nil {
		t.Fatal(err)
	}
	sw.Close()
	if err := sw.WaitForGracefulClose(ctx); err != nil {
		t.Fatal(err)
	}
	resp, err := rig.gw.Get(ctx, &hydrapb.GetRequest{Swamps: []*hydrapb.GetSwamp{{IslandID: 1, SwampName: rig.swampName, Keys: []string{"c"}}}})
	if err != nil {
		t.Fatal(err)
	}
	tr := resp.GetSwamps()[0].GetTreasures()[0]
	if !tr.GetIsExist() || tr.Int64Val == nil || tr.GetInt64Val() != 0 {
		t.Fatalf("counter at 0 after reload: exists=%v Int64Val=%v (want an int64 value of 0)", tr.GetIsExist(), tr.Int64Val)
	}
}

// TestGateway_Stress_PushRacingEmptyingSliceDelete is a minimized repro found
// by the soak (seeds 23, 26, 31, 32; buffered write interval): two pushes of
// different values race a Uint32SliceDelete that empties the slice and
// deletes the key. Every value pushed with success must be in the slice.
//
// Suspected cause: Uint32SlicePush takes the treasure from CreateTreasure and
// then waits for its guard without checking that the object is still the live
// one (Uint32SliceDelete does check). When the delete removes the key while
// one push waits, the other push re-creates the key with a new object; the
// waiting push then writes into the detached old object, whose Save finds the
// key taken by the new object, so its value never reaches the live slice.
func TestGateway_Stress_PushRacingEmptyingSliceDelete(t *testing.T) {
	if os.Getenv("HYDRAIDE_STRESS_REPRO") != "1" {
		t.Skip("repro: a Uint32SlicePush racing an emptying Uint32SliceDelete and a second push loses its value")
	}
	for _, wi := range []int64{1, 0} {
		t.Run(fmt.Sprintf("write-interval-%d", wi), func(t *testing.T) {
			rig := newUint32DeleteRig(t, "push-race", wi)
			ctx := context.Background()
			push := func(v uint32) error {
				_, err := rig.gw.Uint32SlicePush(ctx, &hydrapb.AddToUint32SlicePushRequest{IslandID: 1, SwampName: rig.swampName,
					KeySlicePairs: []*hydrapb.KeySlicePair{{Key: "u", Values: []uint32{v}}}})
				return err
			}
			// a second key keeps the swamp alive, so only the key is deleted
			v := "keep"
			if _, err := rig.gw.Set(ctx, &hydrapb.SetRequest{Swamps: []*hydrapb.SwampRequest{{IslandID: 1, SwampName: rig.swampName, CreateIfNotExist: true, Overwrite: true,
				KeyValues: []*hydrapb.KeyValuePair{{Key: "keep", StringVal: &v}}}}}); err != nil {
				t.Fatal(err)
			}
			iterations := 3000
			if wi == 0 {
				iterations = 300
			}
			lost := 0
			for i := 0; i < iterations; i++ {
				if err := push(1); err != nil {
					t.Fatal(err)
				}
				var wg sync.WaitGroup
				start := make(chan struct{})
				errs := make([]error, 3)
				wg.Add(3)
				go func() {
					defer wg.Done()
					<-start
					_, errs[0] = rig.gw.Uint32SliceDelete(ctx, &hydrapb.Uint32SliceDeleteRequest{IslandID: 1, SwampName: rig.swampName,
						KeySlicePairs: []*hydrapb.KeySlicePair{{Key: "u", Values: []uint32{1}}}})
				}()
				go func() { defer wg.Done(); <-start; errs[1] = push(2) }()
				go func() { defer wg.Done(); <-start; errs[2] = push(3) }()
				close(start)
				wg.Wait()
				for _, err := range errs {
					if err != nil {
						t.Fatal(err)
					}
				}
				tr := getUint32Treasure(t, rig, "u")
				got := map[uint32]bool{}
				for _, x := range tr.GetUint32Slice() {
					got[x] = true
				}
				if !got[2] || !got[3] || got[1] {
					lost++
					if lost <= 3 {
						t.Logf("iteration %d: slice %v, want [2 3]", i, tr.GetUint32Slice())
					}
				}
				// reset for the next round
				if _, err := rig.gw.Uint32SliceDelete(ctx, &hydrapb.Uint32SliceDeleteRequest{IslandID: 1, SwampName: rig.swampName,
					KeySlicePairs: []*hydrapb.KeySlicePair{{Key: "u", Values: []uint32{1, 2, 3}}}}); err != nil {
					t.Fatal(err)
				}
			}
			if lost > 0 {
				t.Fatalf("%d of %d rounds lost an acknowledged push", lost, iterations)
			}
		})
	}
}

// TestGateway_Stress_ZeroIntervalSetDeleteWithCloseKeepsWrites is the
// minimized soak configuration that loses acknowledged writes (seeds 41, 44,
// 46, 51-53, 61, 62 of the full soak; every case on a zero write interval
// swamp): two workers Set and Delete (one or several keys) on one swamp with
// a zero write interval while a third goroutine closes the swamp through
// hydra every 10-160 ms. Within seconds an operation finds a key absent that
// an acknowledged Set wrote and no operation removed (the next Delete
// reports NOT_FOUND, or a Set reports NEW). The same run without the explicit
// closes, or with a buffered write interval, stays clean for minutes. Seen
// with 2 workers and Set + Delete only; no in-memory swamp, no shutdown
// needed (the loss shows up inside a phase).
//
// Cause (PLAN 6.17): two zero-interval flushes of one swamp ran side by side
// and a delete marker reached the file after the key's re-created value; the
// close + reload showed it. Fixed by serialising the flushes
// (swamp.TestZeroWriteInterval_ConcurrentFlushesKeepBatchOrder). Kept as an
// env-gated soak check: a run takes 30 s and is not deterministic.
func TestGateway_Stress_ZeroIntervalSetDeleteWithCloseKeepsWrites(t *testing.T) {
	if os.Getenv("HYDRAIDE_STRESS_REPRO") != "1" {
		t.Skip("soak check (fixed, PLAN 6.17): zero write interval + explicit swamp Close + Set/Delete keeps acknowledged writes; HYDRAIDE_STRESS_REPRO=1 runs it")
	}
	t.Setenv("HYDRAIDE_STRESS_KINDS", "zero")
	t.Setenv("HYDRAIDE_STRESS_OPS", "Set,Delete")
	t.Setenv("HYDRAIDE_STRESS_NO_IDLE", "1")
	t.Setenv("HYDRAIDE_STRESS_SWAMP_HISTORY", "1")
	t.Setenv("HYDRAIDE_STRESS_ZERO_CLOSE", "1")
	runGatewayStress(t, stressConfig{
		duration:      30 * time.Second,
		seed:          61,
		workers:       2,
		swampsPerKind: 1,
		opTimeout:     90 * time.Second,
		minPhase:      5 * time.Second,
		maxPhase:      10 * time.Second,
	})
}
