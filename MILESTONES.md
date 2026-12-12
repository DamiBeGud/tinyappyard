# MVP milestones

| Milestone | Acceptance check | Status |
| --- | --- | --- |
| Foundation | Go starts with a configured SQLite directory and serves the dashboard and health endpoint. | Verified |
| Authentication | First setup closes after use. Login, logout, CSRF, optional email MFA and session expiry apply to workspace access. | Browser setup, login, email OTP and logout passed. Go tests cover CSRF, handoff replay and password reset |
| Registry and hosting | Upload HTML or a static bundle, open public pages signed out, return to a private bookmark after login, and isolate app origins. | Chromium verified publishing, signed-out public access and private bookmark handoff. Go tests passed |
| Persistence | App-scoped PocketBase KV, documents and files survive deployments. Cross-app access is denied. | Integration tests passed with local storage and an S3-compatible service |
| Workers | A versioned JS function can read app data and call an external HTTPS API with a server-held secret, within enforced execution limits. | QuickJS isolation, deadline, memory and mocked HTTPS checks passed |
| SDK and author resources | An author can use documented APIs, a same-origin SDK, working examples and a downloadable skill. | SDK tests, archive validation and packaged worker execution passed |
| Lifecycle | Validate and activate versions atomically, roll back code, export/import app data and restore a backup. | Rollback and portable transfer tests passed. Restored a full backup into a fresh Docker volume |
| Release | Verify the integrated system, including the Nginx deployment, Docker packaging and browser workflows. | Local HTTPS Compose deployment and Chromium smoke tests passed. Linux arm64 and amd64 builds passed |

Run the checks in [README.md](README.md). The [deployment guide](docs/deployment.md) covers DNS, certificate renewal and recovery. Public DNS, certificate issuance and provider-specific credentials are configured by the instance operator.
