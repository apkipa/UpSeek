package db

import (
	"bufio"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func TestSysConfigLocalEvictionAndWildcardInvalidate(t *testing.T) {
	cfg := NewSysConfig(nil, 30*time.Second)
	cfg.putLocal("search.subtitle.candidates", json.RawMessage(`{"c":300}`))
	cfg.putLocal("summary.auto", json.RawMessage(`{"enabled":false}`))

	// Single-key invalidation evicts only the targeted key.
	cfg.handleInvalidatePayload("search.subtitle.candidates")
	cfg.mu.RLock()
	_, hasCandidates := cfg.cache["search.subtitle.candidates"]
	_, hasSummary := cfg.cache["summary.auto"]
	cfg.mu.RUnlock()
	if hasCandidates || !hasSummary {
		t.Fatalf("unexpected cache state after single eviction: candidates=%v summary=%v", hasCandidates, hasSummary)
	}

	// Absent L1 negative-cache entry short-circuits Get without touching DB/Redis.
	cfg.putLocalAbsent("ratelimit.search")
	if _, err := cfg.Get(context.Background(), "ratelimit.search"); !errors.Is(err, ErrConfigNotFound) {
		t.Fatalf("Get on cached absent key = %v, want ErrConfigNotFound", err)
	}

	// Wildcard or reconnect InvalidateAllLocal clears all remaining entries (including absent entries).
	cfg.putLocal("a", json.RawMessage(`{}`))
	cfg.handleInvalidatePayload("*")
	cfg.mu.RLock()
	remaining := len(cfg.cache)
	cfg.mu.RUnlock()
	if remaining != 0 {
		t.Fatalf("expected empty L1 after wildcard invalidation, got %d entries", remaining)
	}
}

func TestSysConfigSingleflightDeduplicatesAndSurvivesFirstCallerCancel(t *testing.T) {
	var queries atomic.Int32
	queryStarted := make(chan struct{})
	releaseQuery := make(chan struct{})
	var startOnce sync.Once

	sqlDB := sql.OpenDB(&stubSysConfigConnector{
		queryFn: func(ctx context.Context, key string) ([]byte, bool, error) {
			queries.Add(1)
			startOnce.Do(func() { close(queryStarted) })
			select {
			case <-releaseQuery:
			case <-ctx.Done():
				return nil, false, ctx.Err()
			}
			return []byte(`{"m":2000}`), true, nil
		},
	})
	defer func() { _ = sqlDB.Close() }()

	cfg := NewSysConfig(&DB{DB: sqlDB}, 30*time.Second)

	const callers = 8
	var wg sync.WaitGroup
	errs := make([]error, callers)
	vals := make([]string, callers)

	firstCtx, cancelFirst := context.WithCancel(context.Background())
	wg.Add(1)
	go func() {
		defer wg.Done()
		raw, err := cfg.Get(firstCtx, "search.subtitle.m")
		errs[0] = err
		vals[0] = string(raw)
	}()

	<-queryStarted
	for i := 1; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			raw, err := cfg.Get(context.Background(), "search.subtitle.m")
			errs[idx] = err
			vals[idx] = string(raw)
		}(i)
	}

	// Cancel the first caller while the shared DB load is in flight: WithoutCancel
	// must keep the singleflight load alive for all callers.
	cancelFirst()
	time.Sleep(15 * time.Millisecond)
	close(releaseQuery)
	wg.Wait()

	if got := queries.Load(); got != 1 {
		t.Fatalf("singleflight DB queries = %d, want 1", got)
	}
	for i := 0; i < callers; i++ {
		if errs[i] != nil || vals[i] != `{"m":2000}` {
			t.Fatalf("caller %d got (%q, %v), want (%q, nil)", i, vals[i], errs[i], `{"m":2000}`)
		}
	}
}

func TestSysConfigL2NullNegativeCachingAndDelete(t *testing.T) {
	redisStub := newStubRESPServer(t)
	rdb := redis.NewClient(&redis.Options{
		Addr:            redisStub.addr(),
		Protocol:        2,
		DisableIdentity: true,
		MaxRetries:      0,
	})
	defer func() { _ = rdb.Close() }()

	var queries atomic.Int32
	sqlDB := sql.OpenDB(&stubSysConfigConnector{
		queryFn: func(_ context.Context, key string) ([]byte, bool, error) {
			queries.Add(1)
			return nil, false, nil // sql.ErrNoRows
		},
	})
	defer func() { _ = sqlDB.Close() }()

	cfg := NewSysConfig(&DB{DB: sqlDB}, 30*time.Second).WithRedis(rdb)
	ctx := context.Background()

	// 1. Pre-populated L2 JSON "null" short-circuits to ErrConfigNotFound without querying DB.
	redisStub.set("upseek:cfg:summary.auto", "null")
	if _, err := cfg.Get(ctx, "summary.auto"); !errors.Is(err, ErrConfigNotFound) {
		t.Fatalf("Get on L2 null sentinel = %v, want ErrConfigNotFound", err)
	}
	if got := queries.Load(); got != 0 {
		t.Fatalf("DB queries after L2 null hit = %d, want 0", got)
	}

	// 2. DB miss writes literal "null" sentinel to L2 and caches absent in L1.
	if _, err := cfg.Get(ctx, "task.retention"); !errors.Is(err, ErrConfigNotFound) {
		t.Fatalf("Get on DB miss = %v, want ErrConfigNotFound", err)
	}
	if got := queries.Load(); got != 1 {
		t.Fatalf("DB queries after miss = %d, want 1", got)
	}
	if l2Val, ok := redisStub.get("upseek:cfg:task.retention"); !ok || l2Val != "null" {
		t.Fatalf("L2 value after DB miss = (%q, %v), want (\"null\", true)", l2Val, ok)
	}
	// Repeat Get hits L1 absent entry without another DB query.
	if _, err := cfg.Get(ctx, "task.retention"); !errors.Is(err, ErrConfigNotFound) {
		t.Fatalf("second Get on absent key = %v, want ErrConfigNotFound", err)
	}
	if got := queries.Load(); got != 1 {
		t.Fatalf("DB queries after L1 absent hit = %d, want 1", got)
	}

	// 3. drop() deletes L2 first and evicts L1.
	cfg.drop(ctx, "task.retention")
	if _, ok := redisStub.get("upseek:cfg:task.retention"); ok {
		t.Fatal("expected L2 key deleted by drop()")
	}
}

// --- minimal stdlib sql/driver stub ---

type stubSysConfigConnector struct {
	queryFn func(ctx context.Context, key string) ([]byte, bool, error)
}

func (c *stubSysConfigConnector) Connect(context.Context) (driver.Conn, error) {
	return &stubSysConfigConn{queryFn: c.queryFn}, nil
}
func (c *stubSysConfigConnector) Driver() driver.Driver { return stubSysConfigDriver{} }

type stubSysConfigDriver struct{}

func (stubSysConfigDriver) Open(string) (driver.Conn, error) { return nil, errors.New("unsupported") }

type stubSysConfigConn struct {
	queryFn func(ctx context.Context, key string) ([]byte, bool, error)
}

func (c *stubSysConfigConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unsupported") }
func (c *stubSysConfigConn) Close() error                        { return nil }
func (c *stubSysConfigConn) Begin() (driver.Tx, error)           { return nil, errors.New("unsupported") }

func (c *stubSysConfigConn) QueryContext(ctx context.Context, _ string, args []driver.NamedValue) (driver.Rows, error) {
	var key string
	if len(args) > 0 {
		key, _ = args[0].Value.(string)
	}
	val, found, err := c.queryFn(ctx, key)
	if err != nil {
		return nil, err
	}
	if !found {
		return &stubRows{}, nil
	}
	return &stubRows{val: val, hasRow: true}, nil
}

type stubRows struct {
	val    []byte
	hasRow bool
	done   bool
}

func (r *stubRows) Columns() []string { return []string{"cfg_value"} }
func (r *stubRows) Close() error      { return nil }
func (r *stubRows) Next(dest []driver.Value) error {
	if !r.hasRow || r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.val
	return nil
}

// --- minimal in-memory RESP2 stub for redis-cache L2 tests ---

type stubRESPServer struct {
	ln   net.Listener
	mu   sync.Mutex
	data map[string]string
}

func newStubRESPServer(t *testing.T) *stubRESPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen stub resp: %v", err)
	}
	s := &stubRESPServer{ln: ln, data: make(map[string]string)}
	go s.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return s
}

func (s *stubRESPServer) addr() string { return s.ln.Addr().String() }

func (s *stubRESPServer) set(k, v string) {
	s.mu.Lock()
	s.data[k] = v
	s.mu.Unlock()
}

func (s *stubRESPServer) get(k string) (string, bool) {
	s.mu.Lock()
	v, ok := s.data[k]
	s.mu.Unlock()
	return v, ok
}

func (s *stubRESPServer) serve() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handle(conn)
	}
}

func (s *stubRESPServer) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r := bufio.NewReader(conn)
	w := bufio.NewWriter(conn)
	for {
		args, err := readRESPArray(r)
		if err != nil || len(args) == 0 {
			return
		}
		cmd := strings.ToUpper(args[0])
		switch cmd {
		case "HELLO":
			_, _ = w.WriteString("-ERR unknown command 'HELLO'\r\n")
		case "PING":
			_, _ = w.WriteString("+PONG\r\n")
		case "GET":
			if len(args) < 2 {
				_, _ = w.WriteString("$-1\r\n")
			} else if v, ok := s.get(args[1]); ok {
				_, _ = fmt.Fprintf(w, "$%d\r\n%s\r\n", len(v), v)
			} else {
				_, _ = w.WriteString("$-1\r\n")
			}
		case "SET":
			if len(args) >= 3 {
				s.set(args[1], args[2])
			}
			_, _ = w.WriteString("+OK\r\n")
		case "DEL":
			removed := 0
			s.mu.Lock()
			for _, k := range args[1:] {
				if _, ok := s.data[k]; ok {
					delete(s.data, k)
					removed++
				}
			}
			s.mu.Unlock()
			_, _ = fmt.Fprintf(w, ":%d\r\n", removed)
		default:
			_, _ = w.WriteString("+OK\r\n")
		}
		if err := w.Flush(); err != nil {
			return
		}
	}
}

func readRESPArray(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	if !strings.HasPrefix(line, "*") {
		return nil, fmt.Errorf("unexpected resp line %q", line)
	}
	n, err := strconv.Atoi(line[1:])
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		lenLine, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		lenLine = strings.TrimRight(lenLine, "\r\n")
		sz, err := strconv.Atoi(strings.TrimPrefix(lenLine, "$"))
		if err != nil {
			return nil, err
		}
		buf := make([]byte, sz+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		out = append(out, string(buf[:sz]))
	}
	return out, nil
}
