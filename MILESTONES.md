# MVP milestones

| Milestone | Acceptance check | Status |
| --- | --- | --- |
| Foundation | Go starts with a configured SQLite directory and serves the dashboard and health endpoint. | Verified |
| Authentication | First setup closes after use. Login, logout, CSRF, optional email MFA and session expiry apply to workspace access. | Browser setup/login and Go integration tests passed |
| Registry and hosting | Upload HTML or a static bundle, open public pages signed out, return to a private bookmark after login, and isolate app origins. | Integration tests passed |
| Persistence | App-scoped PocketBase KV, documents and files survive deployments. Cross-app access is denied. | Integration tests passed |
| Workers | A versioned JS function can read app data and call an external HTTPS API with a server-held secret, within enforced execution limits. | In development |
| SDK and author resources | An author can use documented APIs, a same-origin SDK, working examples and a downloadable skill. | In development |
| Lifecycle | Validate and activate versions atomically, roll back code, export/import app data and restore a backup. | In development |
| Release | Verify the integrated system, including the Nginx deployment, Docker packaging and browser workflows. | In development |
