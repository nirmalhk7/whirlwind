import { connect, createServer } from "node:net";
import { lstat, mkdir, mkdtemp, realpath, rm } from "node:fs/promises";
import { join } from "node:path";

export async function startPlaywrightLoopback(configuredDirectory) {
  // macOS Unix socket paths are limited to 103 bytes, regardless of TMPDIR.
  const directory = configuredDirectory ?? (await mkdtemp("/private/tmp/ww-pw-"));
  const info = await lstat(directory);
  if (
    !/^\/private\/tmp\/(?:ww-run-[0-9]+\/)?ww-pw-[A-Za-z0-9]+$/.test(directory) ||
    (await realpath(directory)) !== directory ||
    !info.isDirectory() ||
    (info.mode & 0o077) !== 0 ||
    info.uid !== process.getuid()
  )
    throw new Error("Invalid private Playwright relay directory");
  const relay = join(directory, "relay.sock");
  const guest = join(directory, "guest");
  const socket = join(guest, "app.sock");
  const connections = new Set();
  const available = new Set();
  const waiting = new Set();
  const track = (connection) => {
    connections.add(connection);
    connection.on("error", () => connection.destroy());
    connection.once("close", () => connections.delete(connection));
  };
  function pair() {
    const client = waiting.values().next().value;
    const app = available.values().next().value;
    if (!client || !app) return;
    waiting.delete(client);
    available.delete(app);
    client.setTimeout(0);
    client.once("close", () => app.destroy());
    app.once("close", () => client.destroy());
    app.write(Buffer.of(0));
    client.pipe(app).pipe(client);
  }
  // The trusted listener never connects to a path the guest can replace.
  const tunnel = createServer((connection) => {
    track(connection);
    available.add(connection);
    connection.once("close", () => available.delete(connection));
    pair();
  });
  const server = createServer((client) => {
    track(client);
    waiting.add(client);
    client.once("close", () => waiting.delete(client));
    client.setTimeout(1000, () => client.destroy());
    pair();
  });
  server.maxConnections = 64;
  tunnel.maxConnections = 64;
  const listen = (server, ...args) =>
    new Promise((ok, bad) => server.listen(...args, ok).once("error", bad));
  const close = async () => {
    for (const connection of connections) connection.destroy();
    await Promise.all(
      [server, tunnel]
        .filter((listener) => listener.listening)
        .map((listener) => new Promise((ok) => listener.close(ok))),
    );
    await rm(directory, { recursive: true, force: true });
  };
  try {
    await mkdir(guest, { mode: 0o700 });
    await listen(tunnel, relay);
    await listen(server, 0, "127.0.0.1");
  } catch (err) {
    await close();
    throw err;
  }
  return { socket, relay, port: server.address().port, close };
}

export async function connectPlaywrightLoopback({ relay, socket }) {
  const connections = new Set();
  let closed = false;
  const track = (connection) => {
    connections.add(connection);
    connection.once("close", () => connections.delete(connection));
    return connection;
  };
  function waitForClient() {
    const tunnel = track(connect({ path: relay }));
    tunnel.on("error", () => tunnel.destroy());
    tunnel.once("data", (data) => {
      if (closed) return;
      // One byte from the launcher marks a new inbound TCP connection.
      tunnel.pause();
      waitForClient();
      const app = track(connect({ path: socket }));
      app.on("error", () => tunnel.destroy());
      app.once("close", () => tunnel.destroy());
      tunnel.once("close", () => app.destroy());
      if (data.length > 1) app.write(data.subarray(1));
      tunnel.pipe(app).pipe(tunnel);
    });
    return tunnel;
  }
  const ready = waitForClient();
  await new Promise((ok, bad) => ready.once("connect", ok).once("error", bad));
  return () => {
    closed = true;
    for (const connection of connections) connection.destroy();
  };
}

export function playwrightRules(cache, loopback) {
  // nono open_port on macOS also enables wildcard binds. Keep TCP listening
  // in the trusted launcher and give the sandbox only this one destination.
  return [
    `(allow network-outbound (remote tcp "localhost:${loopback.port}"))`,
    '(allow mach-register mach-lookup (global-name-regex #"^org\\.chromium\\.Chromium\\.MachPortRendezvousServer\\.[0-9]+$"))',
    "(allow signal (target same-sandbox))",
    `(deny file-write* (subpath ${JSON.stringify(cache)}))`,
  ];
}
