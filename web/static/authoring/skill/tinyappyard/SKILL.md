---
name: tinyappyard
description: Build or adapt ready-to-serve static apps for TinyAppYard using its optional app-scoped SDK and services.
---

# TinyAppYard app authoring

Create a ready-to-serve `index.html` or a ZIP with `index.html` at its root. TinyAppYard serves files as supplied; it does not install dependencies or build source. Use `import { yard } from '/_platform/sdk.js'` inside a module script and optionally `<link rel="stylesheet" href="/_platform/ui/v1/yard.css">`. These platform assets are served locally. Static apps need no SDK.

Each app has its own origin. Private pages initiate sign-in automatically; public pages are visible anonymously, but all data and worker APIs require a signed-in app session. When a public app needs sign-in, link to `/_platform/sign-in?return=%2F` or URL-encode another local return path. Never embed secrets in browser files. App JavaScript can transmit data it can access to external servers.

Use `yard.kv.get(key)` and `yard.kv.set(key, value)` for JSON values; a missing key throws a `YardError` with status 404. `yard.kv.list({page,perPage})` returns `{page,perPage,items}`; `yard.kv.delete(key)` deletes. Document collections use `const c = yard.db.collection('tasks')`: `c.add({title:'Example'})`, `c.get({page:1,perPage:50,filter:{done:false},sort:'-created'})`, `c.find(id)`, `c.update(id,{done:true})` (shallow merge), and `c.delete(id)`. Documents have `{id,data,created,updated}`. Lists default to page 1 and 50 items, up to 100 per page. `yard.db.collections()` lists collection names.

`yard.storage.upload(file)` accepts a non-empty File and returns metadata with an `id`; `yard.storage.list()`, `yard.storage.getUrl(id)` and `yard.storage.delete(id)` list, download and delete. `getUrl` is synchronous; use its result as an anchor href to download an attachment with the app session cookie. Other SDK calls return promises. `yard.session()` identifies an authenticated app session. Mutations automatically acquire a CSRF token. Catch errors and show useful feedback; `YardError` exposes `status`, `code` and `message`. Do not assume a public app has anonymous data access.

Use semantic HTML, native controls, responsive layout and visible feedback. Render user-supplied values with `textContent`, not HTML interpolation. Exercise the app on its hosted app origin with a signed-in session and verify persistence after reload. For direct REST details, read `references/api.md` included alongside this skill.

For workers, package `workers/<name>.js` beside `index.html` in the upload ZIP, outside browser assets. Define a global `function handle(input, ctx)` (async is supported); invoke with `await yard.workers.call('name', input)`. Worker names contain letters, digits, `_` or `-` and start with a letter or digit. Access secrets through `ctx.secrets.get(name)`, never from browser code. See the included API reference for worker services and limits.
