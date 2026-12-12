// Package workers invokes app-supplied JavaScript in a bounded WASM runtime.
package workers

import (
	"context"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/DamiBeGud/tinyappyard/internal/baas"
	"github.com/FourCoreLabs/qjs"
)

const Prefix = "/_platform/v1/workers/"
const maxPayload = 64 << 10
const maxSource = 256 << 10
const invocationTimeout = 5 * time.Second

var namePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$`)

var (
	ErrNotFound = errors.New("worker not found")
	errBusy     = errors.New("worker capacity reached")
	errRun      = errors.New("worker execution failed")
	errTimeout  = errors.New("worker exceeded its execution deadline")
)

type Service struct {
	app    core.App
	load   func(appID, name string) ([]byte, error)
	cipher cipher.AEAD
	policy networkPolicy
	http   *http.Client

	mu     sync.Mutex
	active map[string]bool
}

func New(app core.App, origin, appDomain string, load func(string, string) ([]byte, error)) (*Service, error) {
	seal, err := environmentCipher()
	if err != nil {
		return nil, err
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Hostname() == "" {
		return nil, errors.New("invalid management origin for worker network policy")
	}
	policy := networkPolicy{managementHost: strings.ToLower(parsed.Hostname()), appDomain: strings.ToLower(appDomain)}
	// WASM linear memory is independently limited in the host, including
	// allocations QuickJS does not track in its JS heap budget.
	qjs.SetMaxMemoryPages(512)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	runtime, err := newRuntime(ctx)
	if err != nil {
		return nil, errors.New("could not initialize the WASM worker runtime")
	}
	runtime.Close()
	return &Service{app: app, load: load, cipher: seal, policy: policy,
		http: newHTTPClient(policy, nil), active: make(map[string]bool)}, nil
}

func newRuntime(ctx context.Context) (*qjs.Runtime, error) {
	return qjs.New(qjs.Option{Context: ctx, NoHostFS: true, NoHostModules: true,
		CloseOnContextDone: true, MemoryLimit: 16 << 20, Stdout: io.Discard, Stderr: io.Discard})
}

func (s *Service) acquire(appID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.active) >= 2 || s.active[appID] {
		return false
	}
	s.active[appID] = true
	return true
}

func (s *Service) release(appID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.active, appID)
}

func (s *Service) ServeApp(w http.ResponseWriter, r *http.Request, appID string) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	name := strings.TrimPrefix(r.URL.Path, Prefix)
	switch {
	case !namePattern.MatchString(name):
		problem(w, 404, "not_found", ErrNotFound.Error())
		return
	case r.Method != http.MethodPost:
		w.Header().Set("Allow", "POST")
		problem(w, 405, "method_not_allowed", "Use POST to invoke workers")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPayload))
	var sizeErr *http.MaxBytesError
	if errors.As(err, &sizeErr) {
		problem(w, 413, "too_large", "Worker input exceeds 64 KiB")
		return
	}
	if err != nil || !json.Valid(body) || !utf8.Valid(body) {
		problem(w, 400, "invalid_json", "Expected JSON worker input")
		return
	}
	result, err := s.invoke(r.Context(), appID, name, body)
	switch {
	case err == nil:
		_ = json.NewEncoder(w).Encode(map[string]json.RawMessage{"result": result})
	case errors.Is(err, ErrNotFound):
		problem(w, 404, "not_found", ErrNotFound.Error())
	case errors.Is(err, errBusy):
		problem(w, 429, "worker_busy", errBusy.Error())
	case errors.Is(err, errTimeout):
		problem(w, 504, "worker_timeout", errTimeout.Error())
	default:
		// VM exceptions may include raw input, source and secret values.
		problem(w, 500, "worker_failed", errRun.Error())
	}
}

func problem(w http.ResponseWriter, status int, code, message string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func (s *Service) invoke(ctx context.Context, appID, name string, input json.RawMessage) (json.RawMessage, error) {
	if !s.acquire(appID) {
		return nil, errBusy
	}
	defer s.release(appID)
	source, err := s.load(appID, name)
	if err != nil {
		return nil, err
	}
	if len(source) == 0 || len(source) > maxSource || !utf8.Valid(source) || strings.ContainsRune(string(source), 0) {
		return nil, errRun
	}
	ctx, cancel := context.WithTimeout(ctx, invocationTimeout)
	defer cancel()
	return s.execute(ctx, appID, source, input)
}

func (s *Service) execute(ctx context.Context, appID string, source []byte, input json.RawMessage) (result json.RawMessage, err error) {
	// qjs raises WASM traps as Go panics. Never disclose their error content.
	defer func() {
		if recover() != nil {
			result, err = nil, errRun
		}
		if ctx.Err() != nil {
			result, err = nil, errTimeout
		}
	}()

	runtime, err := newRuntime(ctx)
	if err != nil {
		return nil, errRun
	}
	defer runtime.Close()
	vm := runtime.Context()

	app := s.app.WithContext(ctx)
	calls := bridge{service: s, ctx: ctx, app: app, appID: appID, data: baas.New(app)}
	vm.SetFunc("__yard_bridge", calls.call)
	vm.Global().SetPropertyStr("__yard_input", vm.NewString(string(input)))

	prepared, err := vm.Eval("tinyappyard.js", qjs.Code(workerContext))
	if err != nil {
		return nil, errRun
	}
	prepared.Free()

	script, err := vm.Eval("worker.js", qjs.Code(string(source)))
	if err != nil {
		return nil, errRun
	}
	script.Free()

	// QuickJS Eval waits for a Promise result before returning.
	value, err := vm.Eval("invoke.js", qjs.Code(`__yard_invoke(handle)`))
	if err != nil {
		return nil, errRun
	}
	defer value.Free()
	if !value.IsString() {
		return nil, errRun
	}
	result = json.RawMessage(value.String())
	if len(result) > maxPayload || !json.Valid(result) {
		return nil, errRun
	}
	return result, nil
}
