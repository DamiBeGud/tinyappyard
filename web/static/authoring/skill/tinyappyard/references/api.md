# App-origin REST API

All paths start `/_platform/v1`. Requests use the app's same-origin session cookie. GET `session` returns `{appId,userId,authenticated:true}`. GET `csrf-token` returns `{csrfToken}`. For every mutation, send the token in `X-CSRF-Token` and use the app origin. Anonymous API requests return 401, including on public apps.

| Method | Path | Input and output |
|---|---|---|
| GET | `/kv` | Paginated key/value records |
| GET | `/kv/{key}` | `{key,value}` |
| PUT | `/kv/{key}` | JSON `{value: ...}`; returns `{key,value}` |
| DELETE | `/kv/{key}` | 204 |
| GET | `/collections` | Paginated names |
| GET | `/collections/{name}` | Paginated documents; optional `filter` JSON object and `sort` |
| POST | `/collections/{name}` | JSON object; returns document, 201 |
| GET | `/collections/{name}/{id}` | Document |
| PATCH | `/collections/{name}/{id}` | JSON object, shallow merge; returns document |
| DELETE | `/collections/{name}/{id}` | 204 |
| GET | `/files` | Paginated file metadata |
| POST | `/files` | multipart `file`; returns metadata, 201 |
| GET | `/files/{id}` | Attachment download |
| DELETE | `/files/{id}` | 204 |
| POST | `/workers/{name}` | JSON input; returns `{result: ...}` |

Percent-encode individual path segments. Pagination defaults to `page=1&perPage=50`; max perPage 100. Filter is an object of up to ten top-level scalar equalities. Sort supports `id`, `created`, `updated`, `data.<field>`, optionally prefixed `-`. Errors use `{error:{code,message}}` and HTTP status; 401 means sign-in required, 403 means origin or CSRF failure, 404 means missing, 409 can indicate quota, and 413 means too large. Inputs are subject to deployment limits.

Workers provide synchronous `ctx.kv.get/set/delete/list`, `ctx.db.list` and `ctx.db.collection(name).list/add/get/update/delete`, `ctx.storage.list/delete`, `ctx.secrets.get(name)` and `ctx.fetch(url,{method,headers,body})`. Fetch returns `{status,contentType,body}`. HTTPS requests are restricted to public destinations on port 443, with at most four calls and three redirects. Source is limited to 256 KiB; inputs and outputs to 64 KiB; execution to five seconds and 32 host calls. Configure the instance's worker encryption key before storing secrets. Do not put secrets in builds, exports or logs.
