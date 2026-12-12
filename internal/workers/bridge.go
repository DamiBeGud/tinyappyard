package workers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/DamiBeGud/tinyappyard/internal/baas"
	"github.com/FourCoreLabs/qjs"
)

const workerContext = `
const __yard_invoke = ((host, input, parse, stringify) => {
  delete globalThis.__yard_bridge;
  delete globalThis.__yard_input;

  function call(kind, request) {
    return parse(host(kind, stringify(request)));
  }

  const part = encodeURIComponent;
  function data(method, path, body) {
    return call("data", { method, path, body });
  }

  function query(path, options = {}) {
    const params = [];
    for (const key of ["page", "perPage", "sort", "filter"]) {
      if (options[key] !== undefined) {
        const value = key === "filter" ? stringify(options[key]) : String(options[key]);
        params.push(key + "=" + part(value));
      }
    }
    return params.length ? path + "?" + params.join("&") : path;
  }

  const context = Object.freeze({
    kv: Object.freeze({
      get: key => data("GET", "kv/" + part(key)).value,
      set: (key, value) => data("PUT", "kv/" + part(key), { value }),
      delete: key => data("DELETE", "kv/" + part(key)),
      list: options => data("GET", query("kv", options)),
    }),
    db: Object.freeze({
      list: options => data("GET", query("collections", options)),
      collection(name) {
        const path = "collections/" + part(name);
        return Object.freeze({
          list: options => data("GET", query(path, options)),
          add: document => data("POST", path, document),
          get: id => data("GET", path + "/" + part(id)),
          update: (id, patch) => data("PATCH", path + "/" + part(id), patch),
          delete: id => data("DELETE", path + "/" + part(id)),
        });
      }
    }),
    storage: Object.freeze({
      list: options => data("GET", query("files", options)),
      delete: id => data("DELETE", "files/" + part(id)),
    }),
    secrets: Object.freeze({ get: name => call("secret", name) }),
    fetch: (url, options = {}) => call("https", {
      url, method: options.method, headers: options.headers, body: options.body
    }),
  });
  return async handle => stringify((await handle(parse(input), context)) ?? null);
})(__yard_bridge, __yard_input, JSON.parse, JSON.stringify);
`

type bridge struct {
	service   *Service
	ctx       context.Context
	app       core.App
	appID     string
	data      *baas.Service
	calls     int
	httpCalls int
}

func (b *bridge) call(this *qjs.This) (*qjs.Value, error) {
	b.calls++
	if b.calls > 32 || b.ctx.Err() != nil {
		return nil, errors.New("worker service call limit reached")
	}
	args := this.Args()
	if len(args) != 2 || !args[0].IsString() || !args[1].IsString() {
		return nil, errors.New("invalid worker service arguments")
	}
	raw := json.RawMessage(args[1].String())
	if len(raw) > maxPayload {
		return nil, errors.New("worker request exceeds 64 KiB")
	}
	var result any
	var err error
	switch args[0].String() {
	case "data":
		result, err = b.callData(raw)
	case "secret":
		var name string
		if err := json.Unmarshal(raw, &name); err != nil {
			return nil, errors.New("invalid secret name")
		}
		result, err = b.service.readSecret(b.app, b.appID, name)
	case "https":
		b.httpCalls++
		if b.httpCalls > 4 {
			return nil, errors.New("worker HTTPS call limit reached")
		}
		result, err = b.service.fetch(b.ctx, raw)
	default:
		return nil, errors.New("unknown worker service")
	}
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > 2*maxHTTPBody {
		return nil, errors.New("worker service response exceeds its size limit")
	}
	return this.Context().NewString(string(encoded)), nil
}

func (b *bridge) callData(raw json.RawMessage) (any, error) {
	var input struct {
		Method string          `json:"method"`
		Path   string          `json:"path"`
		Body   json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(raw, &input); err != nil || len(input.Path) > 8192 {
		return nil, errors.New("invalid worker data request")
	}
	target, err := url.ParseRequestURI("/_platform/v1/" + input.Path)
	if err != nil {
		return nil, errors.New("invalid worker data request")
	}
	path := strings.TrimPrefix(target.EscapedPath(), "/_platform/v1/")
	switch root, rest, nested := strings.Cut(path, "/"); root {
	case "kv", "collections":
		switch input.Method {
		case "GET", "POST", "PUT", "PATCH", "DELETE":
		default:
			return nil, errors.New("invalid worker data method")
		}
	case "files":
		if (nested && (rest == "" || input.Method != "DELETE")) || (!nested && input.Method != "GET") {
			return nil, errors.New("worker file service supports listing and deletion")
		}
	default:
		return nil, errors.New("invalid worker data request")
	}
	request, err := http.NewRequestWithContext(b.ctx, input.Method, target.String(), bytes.NewReader(input.Body))
	if err != nil {
		return nil, errors.New("invalid worker data request")
	}
	response := &dataResponse{headers: make(http.Header)}
	b.data.ServeApp(response, request, b.appID)
	if response.status == 204 {
		return nil, nil
	}
	if response.status < 200 || response.status >= 300 {
		// The error code is set by the platform and never contains user data.
		var payload struct{ Error struct{ Code string } }
		_ = json.Unmarshal(response.body.Bytes(), &payload)
		return nil, errors.New("worker data request failed: " + payload.Error.Code)
	}
	if !json.Valid(response.body.Bytes()) {
		return nil, errors.New("worker data response exceeds its size limit")
	}
	return json.RawMessage(response.body.Bytes()), nil
}

type dataResponse struct {
	headers http.Header
	status  int
	body    bytes.Buffer
}

func (r *dataResponse) Header() http.Header    { return r.headers }
func (r *dataResponse) WriteHeader(status int) { r.status = status }
func (r *dataResponse) Write(p []byte) (int, error) {
	if r.body.Len()+len(p) > 2*maxHTTPBody {
		return 0, errors.New("worker data response exceeds its size limit")
	}
	return r.body.Write(p)
}
