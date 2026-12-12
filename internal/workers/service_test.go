package workers

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

func testWorkers(t *testing.T) (*Service, string, string, map[string][]byte) {
	t.Helper()
	t.Setenv("TINYAPPYARD_WORKER_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: t.TempDir()})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ResetBootstrapState() })
	if err := app.RunAllMigrations(); err != nil {
		t.Fatal(err)
	}
	col := core.NewBaseCollection("yard_apps")
	col.Fields.Add(&core.BoolField{Name: "enabled"}, &core.BoolField{Name: "deleted"})
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}
	var ids [2]string
	for i := range ids {
		record := core.NewRecord(col)
		record.Set("enabled", true)
		if err := app.Save(record); err != nil {
			t.Fatal(err)
		}
		ids[i] = record.Id
	}
	scripts := make(map[string][]byte)
	service, err := New(app, "https://yard.example.test", "apps.yard.example.test", func(appID, name string) ([]byte, error) {
		script, ok := scripts[appID+"/"+name]
		if !ok {
			return nil, ErrNotFound
		}
		return script, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return service, ids[0], ids[1], scripts
}

func TestWorkerContextIsIsolated(t *testing.T) {
	s, a, b, scripts := testWorkers(t)
	if err := s.SetSecret(a, "TOKEN", "private token"); err != nil {
		t.Fatal(err)
	}
	row, err := secretRecord(s.app, a, "TOKEN")
	if err != nil || strings.Contains(row.GetString("ciphertext"), "private token") {
		t.Fatalf("secret persisted as plaintext: %v", err)
	}

	scripts[a+"/run"] = []byte(`async function handle(input, ctx) {
	  ctx.kv.set("flag", input.flag);
	  const doc = ctx.db.collection("tasks").add({done: true});
	  return {flag: await ctx.kv.get("flag"), doc: doc.data.done, secret: ctx.secrets.get("TOKEN")};
	}`)
	scripts[b+"/run"] = []byte(`function handle(input, ctx) {
	  return {keys: ctx.kv.list().items, docs: ctx.db.collection("tasks").list().items,
	    secret: ctx.secrets.get("TOKEN"), os: typeof os, std: typeof std, print: typeof print,
        fetch: typeof fetch, bridge: typeof globalThis.__yard_bridge};
	}`)
	first, err := s.invoke(context.Background(), a, "run", json.RawMessage(`{"flag":9}`))
	if err != nil || string(first) != `{"flag":9,"doc":true,"secret":"private token"}` {
		t.Fatalf("unexpected result: %s (%v)", first, err)
	}
	second, err := s.invoke(context.Background(), b, "run", json.RawMessage(`null`))
	if err != nil || string(second) != `{"keys":[],"docs":[],"secret":null,"os":"undefined","std":"undefined","print":"undefined","fetch":"undefined","bridge":"undefined"}` {
		t.Fatalf("cross-app or host capability visible: %s (%v)", second, err)
	}

	scripts[a+"/fail"] = []byte(`function handle(_, ctx) { throw new Error(ctx.secrets.get("TOKEN")); }`)
	request := httptest.NewRequest("POST", Prefix+"fail", strings.NewReader("null"))
	response := httptest.NewRecorder()
	s.ServeApp(response, request, a)
	if response.Code != 500 || strings.Contains(response.Body.String(), "private token") {
		t.Fatalf("worker error leaked its secret: %d %s", response.Code, response.Body)
	}

	scripts[a+"/run"] = []byte(`async function handle() {
	  try { await import("qjs:std"); return "loaded"; }
	  catch (_) { return "blocked"; }
	}`)
	got, err := s.invoke(context.Background(), a, "run", json.RawMessage(`null`))
	if err != nil || string(got) != `"blocked"` {
		t.Fatalf("host module import: %s (%v)", got, err)
	}
}

func TestWorkerDeadlineAndMemory(t *testing.T) {
	s, a, _, _ := testWorkers(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := s.execute(ctx, a, []byte(`function handle() { while (true) {} }`), json.RawMessage(`null`))
	if !errors.Is(err, errTimeout) || time.Since(start) > 2*time.Second {
		t.Fatalf("runaway worker did not terminate on its deadline: %v (%s)", err, time.Since(start))
	}
	ctx, cancel = context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result, err := s.execute(ctx, a, []byte(`function handle() {
	  try {
	    const buffers = [];
	    for (let i = 0; i < 10; i++) buffers.push(new Uint8Array(8 * 1024 * 1024));
	    return "allocated";
	  } catch (_) { return "limited"; }
	}`), json.RawMessage(`null`))
	if errors.Is(err, errTimeout) || (err == nil && string(result) != `"limited"`) {
		t.Fatalf("worker unexpectedly allocated memory: %s (%v)", result, err)
	}
	result, err = s.execute(ctx, a, []byte(`function handle() { return "healthy"; }`), json.RawMessage(`null`))
	if err != nil || string(result) != `"healthy"` {
		t.Fatalf("fresh worker unavailable after resource pressure: %s (%v)", result, err)
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWorkerHTTPSWithSecret(t *testing.T) {
	s, a, _, scripts := testWorkers(t)
	if err := s.SetSecret(a, "TOKEN", "private token"); err != nil {
		t.Fatal(err)
	}
	scripts[a+"/run"] = []byte(`async function handle(_, ctx) {
	  const response = await ctx.fetch("https://api.example.test/start", {
	    headers: { Authorization: "Bearer " + ctx.secrets.get("TOKEN") }
	  });
	  return JSON.parse(response.body);
	}`)
	calls := 0
	s.http = newHTTPClient(s.policy, transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			if r.Header.Get("Authorization") != "Bearer private token" {
				t.Fatal("secret did not reach the external API")
			}
			return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"https://other.example.test/next"}}, Body: http.NoBody}, nil
		}
		if r.Header.Get("Authorization") != "" {
			t.Fatal("authorization forwarded to redirected origin")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"healthy":true}`))}, nil
	}))
	request := httptest.NewRequest("POST", Prefix+"run", strings.NewReader("null"))
	response := httptest.NewRecorder()
	s.ServeApp(response, request, a)
	if calls != 2 || response.Code != 200 || strings.TrimSpace(response.Body.String()) != `{"result":{"healthy":true}}` {
		t.Fatalf("invalid worker HTTPS result %d %q (calls=%d)", response.Code, response.Body, calls)
	}

	for _, host := range []string{"https://127.0.0.1", "https://169.254.169.254", "https://[::ffff:10.0.0.1]",
		"https://yard.example.test", "https://sample.apps.yard.example.test", "https://public.example.test:8443", "http://public.example.test"} {
		raw, _ := json.Marshal(httpsInput{URL: host})
		if _, err := s.fetch(context.Background(), raw); err == nil {
			t.Fatalf("worker accessed restricted URL: %s", host)
		}
	}
	for _, ip := range []string{"192.168.3.4", "100.64.0.8", "fe80::1", "64:ff9b::a00:1", "2002:7f00:1::"} {
		if publicIP(netip.MustParseAddr(ip)) {
			t.Fatalf("worker accepted restricted network: %s", ip)
		}
	}
	if _, err := dialPublic(context.Background(), "tcp", "localhost:443"); err == nil ||
		!strings.Contains(err.Error(), "restricted network") {
		t.Fatalf("resolver did not block a hostname resolving to loopback: %v", err)
	}
	s.http = newHTTPClient(s.policy, transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() != "api.example.test" {
			t.Fatalf("redirect followed to restricted host: %s", r.URL)
		}
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"https://127.0.0.1/"}}, Body: http.NoBody}, nil
	}))
	if _, err := s.invoke(context.Background(), a, "run", json.RawMessage(`null`)); err == nil {
		t.Fatal("restricted redirect unexpectedly succeeded")
	}
}
