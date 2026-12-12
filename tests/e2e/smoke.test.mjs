import assert from "node:assert/strict";
import { execFile, spawn } from "node:child_process";
import { once } from "node:events";
import { get } from "node:http";
import { mkdtemp, rm } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { chromium } from "playwright";

const project = fileURLToPath(new URL("../../", import.meta.url));
const examples = join(project, "web", "static", "authoring", "examples");
const email = "owner@example.test";
const password = "browser-test-workspace-password";
const run = promisify(execFile);

async function availablePort() {
  const listener = createServer().listen(0, "127.0.0.1");
  await once(listener, "listening");
  const { port } = listener.address();
  listener.close();
  await once(listener, "close");
  return port;
}

async function startYard(t) {
  const dir = await mkdtemp(join(tmpdir(), "tinyappyard-e2e-"));
  let server;
  t.after(async () => {
    if (server?.pid && server.exitCode === null && server.signalCode === null) {
      const exited = once(server, "exit");
      server.kill("SIGTERM");
      await exited;
    }
    await rm(dir, { recursive: true, force: true });
  });
  const binary = join(dir, process.platform === "win32" ? "tinyappyard.exe" : "tinyappyard");
  const env = Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith("TINYAPPYARD_")));
  await run("go", ["build", "-mod=readonly", "-o", binary, "."], { cwd: project, env });

  const port = await availablePort();
  const origin = `http://localhost:${port}`;
  server = spawn(binary, ["serve", `--http=127.0.0.1:${port}`, `--dir=${join(dir, "data")}`], {
    env: { ...env, TINYAPPYARD_ORIGIN: origin, TINYAPPYARD_APP_DOMAIN: "apps.localhost" },
    stdio: ["ignore", "pipe", "pipe"],
  });
  let logs = "";
  let launchError;
  server.on("error", (error) => { launchError = error; });
  for (const stream of [server.stdout, server.stderr]) {
    stream.on("data", (chunk) => { logs = (logs + chunk).slice(-4096); });
  }
  for (let attempt = 0; attempt < 100; attempt++) {
    if (launchError || server.exitCode !== null) break;
    const ready = await new Promise((resolve) => {
      const probe = get({
        host: "127.0.0.1", port, path: "/health", headers: { Host: new URL(origin).host },
      }, (response) => {
        response.resume();
        resolve(response.statusCode === 200);
      });
      probe.on("error", () => resolve(false));
      probe.setTimeout(1000, () => probe.destroy());
    });
    if (ready) return { origin, port };
    await delay(100);
  }
  throw new Error(`TinyAppYard did not start: ${launchError ?? logs}`);
}

async function enterCredentials(page) {
  await page.getByLabel("Email", { exact: true }).fill(email);
  await page.getByLabel("Password", { exact: true }).fill(password);
}

async function publish(page, origin, { name, slug, file, publicPage = false }) {
  await page.goto(origin);
  await page.getByRole("link", { name: "Publish app" }).click();
  await page.getByLabel("App name").fill(name);
  await page.getByLabel("URL slug").fill(slug);
  if (publicPage) {
    await page.getByLabel("Allow public visits").check();
  } else {
    await page.getByLabel("Use index.html for client-side routes").check();
  }
  await page.getByLabel("App build").setInputFiles(join(examples, file));
  await page.getByRole("button", { name: "Publish app", exact: true }).click();
  await page.getByRole("heading", { name, exact: true }).waitFor();
}

test("workspace publishes private to-dos and a public presentation", { timeout: 180_000 }, async (t) => {
  const { origin, port } = await startYard(t);
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const errors = [];
  const page = await browser.newPage();
  page.setDefaultTimeout(10_000);
  page.on("pageerror", (error) => errors.push(error.message));

  await page.goto(origin);
  await page.getByRole("heading", { name: "Set up TinyAppYard" }).waitFor();
  await enterCredentials(page);
  await page.getByRole("button", { name: "Create workspace" }).click();
  await page.getByRole("heading", { name: "Sign in" }).waitFor();
  await enterCredentials(page);
  await page.getByRole("button", { name: "Sign in" }).click();
  await page.getByRole("heading", { name: "Your yard" }).waitFor();

  await publish(page, origin, { name: "Private to-dos", slug: "todo", file: "todo.html" });
  await publish(page, origin, {
    name: "Public presentation", slug: "public", file: "presentation.html", publicPage: true,
  });
  await page.getByRole("link", { name: "Authoring & API docs" }).click();
  await page.getByRole("heading", { name: "Build for TinyAppYard" }).waitFor();

  // A new browser context has neither a workspace session nor any app cookies.
  const visitor = await browser.newPage();
  visitor.setDefaultTimeout(10_000);
  visitor.on("pageerror", (error) => errors.push(error.message));
  await visitor.goto(`http://public.apps.localhost:${port}/`);
  await visitor.getByRole("heading", { name: "Ideas worth sharing" }).waitFor();

  const bookmark = `http://todo.apps.localhost:${port}/lists/today?filter=open`;
  await visitor.goto(bookmark);
  await visitor.getByRole("heading", { name: "Sign in" }).waitFor();
  await enterCredentials(visitor);
  await visitor.getByRole("button", { name: "Sign in" }).click();
  await visitor.waitForURL(bookmark);
  await visitor.getByRole("heading", { name: "My to-dos" }).waitFor();

  const task = "Check that the task survives a reload";
  await visitor.getByLabel("New task").fill(task);
  await visitor.getByRole("button", { name: "Add task" }).click();
  await visitor.getByRole("checkbox", { name: task }).waitFor();
  await visitor.reload();
  await visitor.getByRole("checkbox", { name: task }).waitFor();

  await visitor.goto(origin);
  await visitor.getByRole("button", { name: "Log out" }).click();
  await visitor.getByRole("heading", { name: "Sign in" }).waitFor();
  await visitor.goto(bookmark);
  await visitor.getByRole("heading", { name: "Sign in" }).waitFor();
  assert.deepEqual(errors, [], "browser page errors");
});
