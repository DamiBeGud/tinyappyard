# TinyAppYard

**Small apps. Your own space.**

TinyAppYard gives ready-to-serve, often AI-generated apps a permanent home on a self-hosted instance. The owner can upload one HTML file, a set of HTML, CSS, JS and asset files, or a ZIP containing a static build. Static sites work without integrating any platform library.

## Agreed product decisions

| Area | Behavior |
| --- | --- |
| Workspace | One shared workspace. Registered users can publish and use apps. Public registration is disabled. User roles may be added later. |
| Visibility | Private by default. A direct private bookmark takes a signed-out visitor through login and returns them to the requested page. A public app's pages and assets open without platform login. Anonymous BaaS access is deferred. |
| App isolation | Give each app its own origin and host-only app session. Keep the management origin separate. Isolate records, files, secrets and workers by immutable app ID. |
| Backend | One Go application embeds PocketBase and SQLite. Nginx fronts the platform. Support a persistent data directory and Docker Compose deployment. |
| BaaS | Wrap PocketBase records and queries for document collections and key-value storage. SQLite is the backing database. File APIs use PocketBase storage, initially local, with S3-compatible storage as an option. |
| SDK | Offer a thin, optional JavaScript wrapper with TypeScript declarations over an app-scoped REST API. Support direct same-origin import from plain HTML. |
| Workers | Authors can bundle small backend JavaScript functions and invoke them through the SDK. Workers can call external HTTPS APIs using per-app secrets. Version and activate worker code together with its frontend. Rollback preserves persistent data. |
| UI | Create a lightweight, element-oriented CSS library inspired by Pico CSS. Use it for the dashboard and make it optional for uploaded apps. Use a dark default theme, a light alternative, Inter for interface text, JetBrains Mono for code and Lucide icons. |
| Developer experience | Deliver BaaS reference docs, working examples and a downloadable AI skill for building apps with the SDK. |

## Delivery direction

1. Establish the Go/PocketBase foundation, persistent directory and server-rendered dashboard.
2. Verify the hosting flow with a public portfolio and a private app that supports direct bookmarks. Add app-scoped records and attachments, then exercise the SDK from plain HTML.
3. Execute worker JavaScript in a fresh QuickJS WebAssembly instance using wazero. Limit each invocation to five seconds, 16 MiB of JavaScript heap and 32 MiB of WebAssembly linear memory. Workers access app data, secrets and outbound HTTPS through explicit host functions.
4. Cover version activation, rollback, portable export/import and backups. Ship documentation and the app-author skill against verified examples.

Keep the deployment operation reusable. A future MCP tool should be able to publish through the same operation as the dashboard. The planned catalog distributes ready-to-use apps and AI skills. Public forms, CRM integrations and platform plugins can be designed when their use cases are picked up.
