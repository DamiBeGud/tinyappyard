# Working on TinyAppYard

Read [PROJECT.md](PROJECT.md) for product decisions and open design questions. This repository is in the planning stage. Start implementation only when the user requests it.

## Development coordination

The primary agent orchestrates development. It scopes milestones, writes and assigns tickets, resolves design questions, and reviews the combined changes. Delegate all implementation code, tests, and fixes to Sol or Terra.

- Assign **Sol** complex work such as designing the app-session handoff, enforcing worker isolation, or coordinating a change across the API and SDK.
- Assign **Terra** simple, well-specified work such as adding a dashboard template from an agreed design or covering a defined SDK behavior with a test.
- Run at most **three subagents concurrently** across the project task. The primary agent owns dispatch. Give independent tickets distinct edit scopes and sequence work that depends on a shared interface.
- Give each assignee a ticket with the intended outcome, scope, dependencies, and verifiable acceptance criteria. Ask the assignee to report changes, checks run, and unresolved issues.
- Before closing a ticket, review the diff against its acceptance criteria and verify the relevant checks. Route corrections to a coding subagent. Before reporting a milestone complete, verify that the changes work together.

## Platform conventions

- Extend PocketBase in Go. Check the official [Go documentation](https://pocketbase.io/docs/go-overview/) for the chosen version before implementing a feature. Pin dependencies and reuse PocketBase authentication, records, migrations and file handling.
- Keep the dashboard server-rendered with Go HTML templates. Use ordinary forms and links, adding HTMX for partial updates. Embed platform assets locally and keep Node.js and npm out of the production runtime.
- Develop the shared TinyAppYard UI library in a Pico CSS style. Start with semantic HTML and native controls. Share theme tokens, visible focus states and responsive styles across the dashboard and optional UI distribution for hosted apps. Keep the UI library independent of the BaaS SDK.
- Use Nginx for TLS and reverse proxying. Route app assets and API requests through the same Go access checks. Resolve the immutable app ID from a verified hostname and enforce that scope in every data operation.
- Keep authorization decisions in one place. All registered users have equal capabilities in v1. Preserve the distinction between an anonymous visitor and a signed-in user.
- Serve uploaded builds as supplied. Keep upload handling limited to deployment integrity and resource limits, including safe extraction inside the deployment directory. Skip source review, dependency installation and builds.
- Give uploaded workers an isolated execution boundary, app-scoped services and per-app secrets. Reserve PocketBase extension hooks for trusted platform code. Package worker source with the portable build and keep it outside the browser asset directory. Exclude secrets and platform credentials from served files, logs and portable app exports.

## Changes and verification

- Until the MVP is complete, the primary agent may commit or merge reviewed changes directly to `main` and push to `origin/main` after the relevant checks pass. Pull requests are optional during this period. Revisit the workflow at the MVP milestone.
- Implement the requested milestone in small, usable increments. Avoid empty packages and speculative plugin infrastructure.
- Keep the REST contract, optional browser SDK and copyable HTML examples in sync. Document authentication requirements, inputs, outputs and errors for each exposed BaaS operation.
- For changes to access or routing, exercise a direct private bookmark before and after login, a signed-out public visit, private asset access and cross-app data isolation. For deployment changes, check that a failed update leaves the active version usable.
- Use Go tests for backend behavior and browser tests for user-facing flows. Document actual build and test commands once they exist.
