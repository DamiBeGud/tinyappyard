# TinyAppYard

**Small apps. Your own space.**

TinyAppYard gives ready-to-serve apps a permanent home on a self-hosted instance. Publish a single HTML file or a ZIP of a static build. Keep each app private by default or make its pages and assets public. Hosted apps can use app-scoped storage and optional JavaScript workers.

## Run locally

Use Go 1.27 or later. TinyAppYard embeds PocketBase v0.43.1 and the dashboard assets.

```sh
go run . serve --http=127.0.0.1:8090 --dir=./pb_data
```

Open [the local dashboard](http://localhost:8090/) to set up the first workspace account. Use `localhost:8090` for management and `<slug>.apps.localhost:8090` for uploaded apps. If your HTTP client does not resolve an app hostname, map it to `127.0.0.1` for local testing. The workspace shares apps and data with every trusted account.

`GET /health` (also `/healthz`) on the management hostname returns HTTP 200 and `{"status":"ok"}`. Keep the same data directory across restarts.

## Deploy with Docker Compose

The Compose stack runs TinyAppYard and Nginx with a persistent data volume. Set up DNS for the management host and wildcard app domain, provide TLS certificates, and configure the instance in `.env`. Follow the [deployment guide](docs/deployment.md) for setup, authentication email, S3, and backup recovery.

## Build and check

```sh
go test ./...
go build -o bin/tinyappyard .
./bin/tinyappyard serve --http=127.0.0.1:8090 --dir=./pb_data
```

With Node.js available for development, run the browser SDK unit tests with `node --test tests/sdk.test.mjs`.

### Browser smoke test

With Go on your PATH and Node.js 20 or later, install the development-only Playwright dependency and Chromium, then run the test.

```sh
npm --prefix tests/e2e ci
npm --prefix tests/e2e exec -- playwright install --only-shell chromium
npm --prefix tests/e2e test
```

On Linux, use `playwright install --with-deps --only-shell chromium` if Chromium's system libraries are missing. The test starts TinyAppYard on a free loopback port with a temporary database. It covers first setup, login, private publishing, a bookmarked page after sign-in, task persistence across reloads, a signed-out public visit, and logout.

The dashboard links to the authoring guide and downloadable skill. See [PROJECT.md](PROJECT.md) for product decisions and [MILESTONES.md](MILESTONES.md) for verification status.
