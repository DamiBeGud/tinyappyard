# TinyAppYard

TinyAppYard gives ready-to-serve apps a permanent home on a self-hosted instance. See [PROJECT.md](PROJECT.md) for the product decisions and delivery milestones.

## Run locally

Use Go 1.27 or later. The server embeds PocketBase v0.43.1, the dashboard template and the platform assets.

Run this milestone on loopback for local development. PocketBase's management console at `/_/` and its default API routes are enabled. TinyAppYard authentication and host restrictions are planned for later milestones.

```sh
go run . serve --http=127.0.0.1:8090 --dir=./pb_data
```

Open <http://127.0.0.1:8090/> for the dashboard. `GET /healthz` returns HTTP 200 and `{"status":"ok"}` without authentication. The optional shared stylesheet is available at `/_platform/ui/v1/yard.css`.

On first start, PocketBase prints a one-time link to create its management superuser. You can open the TinyAppYard dashboard before completing that setup.

PocketBase writes its SQLite databases and local storage to `./pb_data` by default, relative to the working directory. Pass `--dir=/absolute/path/to/data` to keep that state in a different location. Use the same directory on restart to retain the instance's data.

## Build and check

```sh
go test ./...
go build -o bin/tinyappyard .
./bin/tinyappyard serve --http=127.0.0.1:8090 --dir=./pb_data
```
