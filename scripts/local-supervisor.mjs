import { execFile, spawn } from "node:child_process";
import { createConnection } from "node:net";
import { createHash, randomBytes } from "node:crypto";
import { lstat, mkdir, open, readFile, realpath, rename, rm, writeFile } from "node:fs/promises";
import { homedir, tmpdir } from "node:os";
import { basename, dirname, join } from "node:path";
import { StringDecoder } from "node:string_decoder";
import { promisify } from "node:util";
import {
  drainOwnedProcesses,
  ownedProcesses,
  readLegacyState,
  signal,
  stopLegacyLauncher,
} from "./launcher-processes.mjs";
import { withLock } from "./launcher-lock.mjs";
import { launcherPaths, releaseCommand } from "./launcher-paths.mjs";

const exec = promisify(execFile);
const wait = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const supervisorToken = "WHIRLWIND_SUPERVISOR_TOKEN";

export async function localConfiguration(env = process.env) {
  const { root, data, settings } = await launcherPaths(env);
  const owner = typeof process.getuid === "function" ? process.getuid() : "unknown";
  const socketDirectory = await canonicalSocketDirectory(data);
  const key = createHash("sha256").update(socketDirectory).digest("hex").slice(0, 16);
  return {
    root,
    data,
    settings,
    socket: join("/tmp", `whirlwind-${owner}`, `${key}.sock`),
    log: join(data, "whirlwind-supervisor.log"),
    state: join(data, "control", "supervisor.json"),
    commandDirectory: join(data, "launcher"),
  };
}

// Resolve existing ancestors so the endpoint stays stable when start creates state.
async function canonicalSocketDirectory(data) {
  try {
    return await realpath(data);
  } catch (error) {
    const parent = dirname(data);
    if (error.code !== "ENOENT" || parent === data) return data;
    return join(await canonicalSocketDirectory(parent), basename(data));
  }
}

function connect(path, timeout = 500) {
  return new Promise((resolve, reject) => {
    const socket = createConnection(path);
    const timer = setTimeout(() => {
      socket.destroy();
      reject(new Error("Supervisor connection timed out"));
    }, timeout);
    socket.once("connect", () => {
      clearTimeout(timer);
      resolve(socket);
    });
    socket.once("error", (error) => {
      clearTimeout(timer);
      reject(error);
    });
  });
}

async function socketIsActive(path) {
  try {
    const socket = await connect(path, 500);
    socket.destroy();
    return true;
  } catch (error) {
    if (["ECONNREFUSED", "ENOENT", "ETIMEDOUT"].includes(error.code)) return false;
    throw error;
  }
}

export async function request(config, operation, fields = {}) {
  const socket = await connect(config.socket, 1500);
  try {
    const request = {
      event_cursor: 0,
      limit: 1,
      ...fields,
      request_id: randomBytes(12).toString("hex"),
      operation,
    };
    if (!operation.startsWith("inspect."))
      request.idempotency_key = randomBytes(24).toString("hex");
    const message = JSON.stringify(request);
    return await new Promise((resolve, reject) => {
      const decoder = new StringDecoder("utf8");
      let receivedBytes = 0;
      let output = "";
      socket.setTimeout(3000, () => reject(new Error("Supervisor response timed out")));
      socket.on("data", (chunk) => {
        receivedBytes += chunk.length;
        if (receivedBytes > 1_048_576) {
          reject(new Error("Supervisor response exceeded 1 MiB"));
          return;
        }
        const decoded = decoder.write(chunk);
        output += decoded;
        if (!decoded.includes("\n")) return;
        try {
          // Include any incomplete trailing bytes from the chunk that ended the frame.
          const response = JSON.parse(output + decoder.end());
          if (response.request_id !== request.request_id)
            throw new Error("Supervisor response request_id mismatch");
          if (response.error) reject(new Error(response.error));
          else resolve(response);
        } catch (error) {
          reject(error);
        }
      });
      const rejectIncomplete = () =>
        reject(new Error("Supervisor socket closed before a complete response"));
      socket.once("end", rejectIncomplete);
      socket.once("close", rejectIncomplete);
      socket.once("error", reject);
      socket.end(message + "\n");
    });
  } finally {
    socket.destroy();
  }
}

async function legacyInstance(config) {
  const state = await readLegacyState(join(config.commandDirectory, "state.json"));
  return Boolean(state && (await ownedProcesses(state)).length);
}

async function buildSupervisor(config) {
  const runtime = join(config.data, "runtime");
  await mkdir(runtime, { recursive: true, mode: 0o700 });
  const temporary = join(runtime, `.whirlwind-supervisor-${process.pid}`);
  const binary = join(runtime, "whirlwind-supervisor");
  const verifierTemporary = join(runtime, `.whirlwind-verify-${process.pid}`);
  const verifier = join(runtime, "whirlwind-verify");
  try {
    await exec("go", ["build", "-o", temporary, "./cmd/whirlwind"], {
      cwd: config.root,
      timeout: 300_000,
      maxBuffer: 4 * 1024 * 1024,
    });
    await exec("go", ["build", "-o", verifierTemporary, "./cmd/whirlwind-verify"], {
      cwd: config.root,
      timeout: 300_000,
      maxBuffer: 4 * 1024 * 1024,
    });
    await rename(verifierTemporary, verifier);
    await rename(temporary, binary);
  } catch (error) {
    await recordBuildFailure(config, error);
    throw new Error(`Supervisor build failed. Logs: ${config.log}`);
  } finally {
    await Promise.all([rm(temporary, { force: true }), rm(verifierTemporary, { force: true })]);
  }
  return binary;
}

async function recordBuildFailure(config, error) {
  await mkdir(dirname(config.log), { recursive: true, mode: 0o700 });
  const log = await open(config.log, "a", 0o600);
  try {
    await log.chmod(0o600);
    await log.writeFile(
      `${new Date().toISOString()} Supervisor build failed\n${error.stderr || error.stdout || error.message}\n`,
    );
    await log.sync();
  } finally {
    await log.close();
  }
}

export async function startSupervisor() {
  const config = await localConfiguration();
  await rejectInspectionOnlyState(config.data);
  return withLock({ directory: config.commandDirectory }, () => startLocked(config));
}

async function rejectInspectionOnlyState(data) {
  try {
    await lstat(join(data, "inspection-only.state"));
  } catch (error) {
    if (error.code === "ENOENT") return;
    throw error;
  }
  throw new Error(
    "SQLite backup state is inspection only: external recovery files were not captured; supervisor startup is blocked.",
  );
}

async function startLocked(config) {
  await rejectInspectionOnlyState(config.data);
  if (await isHealthy(config)) {
    console.log("Whirlwind supervisor is already running.");
    return 0;
  }
  if (await socketIsActive(config.socket))
    throw new Error(
      `Control socket ${config.socket} is active but did not return a matching Whirlwind supervisor response; refusing to replace it.`,
    );
  if (await legacyInstance(config))
    throw new Error(
      "A legacy HTTP/browser instance owns this data directory. Run `./bin/whirlwind stop` to stop its owned processes, then run `./bin/whirlwind start` again.",
    );
  const orphan = await readSupervisorState(config);
  if (orphan && (await ownedProcesses(orphan, supervisorToken)).length) {
    throw new Error(
      "A Whirlwind supervisor process still owns this state directory but its socket is unavailable. Run `./bin/whirlwind stop` before starting it again.",
    );
  }
  const bundled = await releaseCommand(config.root, "whirlwind");
  const binary = bundled || (await buildSupervisor(config));
  const verifier =
    process.env.WHIRLWIND_VERIFY_BIN ||
    (bundled
      ? await releaseCommand(config.root, "whirlwind-verify")
      : join(config.data, "runtime", "whirlwind-verify"));
  await mkdir(dirname(config.log), { recursive: true, mode: 0o700 });
  const log = await open(config.log, "a", 0o600);
  const state = {
    version: 1,
    token: randomBytes(16).toString("hex"),
    pid: 0,
    root: config.root,
    startedAt: new Date().toISOString(),
  };
  try {
    const child = spawn(
      binary,
      ["--supervisor", "--data", config.data, "--settings", config.settings],
      {
        cwd: config.root,
        env: {
          ...process.env,
          WHIRLWIND_DATA_DIR: config.data,
          WHIRLWIND_SETTINGS_FILE: config.settings,
          WHIRLWIND_VERIFY_BIN: verifier,
          [supervisorToken]: state.token,
        },
        detached: true,
        stdio: ["ignore", log.fd, log.fd],
      },
    );
    await new Promise((resolve, reject) => {
      child.once("spawn", resolve);
      child.once("error", reject);
    });
    await registerSupervisor(config, state, child);
  } finally {
    await log.close();
  }
  const deadline = Date.now() + 30_000;
  let lastError;
  while (Date.now() < deadline) {
    try {
      await request(config, "inspect.events");
      console.log(`Whirlwind supervisor started. State: ${config.data}`);
      return 0;
    } catch (error) {
      lastError = error;
      await wait(150);
    }
  }
  throw new Error(
    `Supervisor did not become ready: ${lastError?.message || "startup timed out"}. Logs: ${config.log}`,
  );
}

async function registerSupervisor(config, state, child) {
  state.pid = child.pid;
  try {
    await saveSupervisorState(config, state);
  } catch (registrationError) {
    try {
      child.kill("SIGTERM");
      const processes = await ownedProcesses(state, supervisorToken);
      if (!(await drainOwnedProcesses(state, processes, supervisorToken))) {
        throw new Error(`Managed supervisor remains active. Inspect ${config.log}`);
      }
    } catch (cleanupError) {
      throw new Error(
        `${registrationError.message}; supervisor cleanup failed: ${cleanupError.message}`,
        {
          cause: registrationError,
        },
      );
    }
    throw registrationError;
  } finally {
    child.unref();
  }
}

async function readSupervisorState(config) {
  try {
    const state = JSON.parse(await readFile(config.state, "utf8"));
    if (
      state.version !== 1 ||
      !/^[a-f0-9]{32}$/.test(state.token) ||
      !Number.isInteger(state.pid) ||
      state.pid < 1
    )
      return null;
    return state;
  } catch (error) {
    if (error.code === "ENOENT") return null;
    throw new Error(`Cannot read ${config.state}: ${error.message}`);
  }
}

async function saveSupervisorState(config, state) {
  await mkdir(dirname(config.state), { recursive: true, mode: 0o700 });
  const temporary = `${config.state}.${process.pid}`;
  try {
    await writeFile(temporary, JSON.stringify(state) + "\n", { mode: 0o600 });
    await rename(temporary, config.state);
  } finally {
    await rm(temporary, { force: true });
  }
}

export async function isHealthy(config) {
  try {
    const result = await request(config, "inspect.events");
    return Array.isArray(result.result);
  } catch {
    return false;
  }
}

async function stateEntry(path) {
  try {
    return await lstat(path);
  } catch (error) {
    if (error.code === "ENOENT") return null;
    throw error;
  }
}

async function reportPreParityState(data) {
  const directory = await stateEntry(data);
  if (directory && !directory.isDirectory()) return;
  if (await stateEntry(join(data, "index.db"))) return;

  const oldRoot = join(homedir(), ".local/share/whirlwind");
  const parity = join(oldRoot, "parity-v1");
  if ((await stateEntry(join(parity, "whirlwind.db")))?.isFile()) {
    console.error(
      `Previous state found at ${parity}. Set WHIRLWIND_DATA_DIR to that directory to use it in place.`,
    );
    return;
  }
  const previous = join(oldRoot, "whirlwind.db");
  if (!(await stateEntry(previous))?.isFile()) return;
  console.error(
    `Pre-parity database found at ${previous}.\nKeep the old state and use an older Whirlwind build compatible with it to access pending work.\nTo start fresh in ${data}, run ./bin/whirlwind start.`,
  );
}

export async function supervisorStatus() {
  const config = await localConfiguration();
  if (await isHealthy(config)) {
    console.log(`Whirlwind supervisor: running\nState: ${config.data}\nLogs: ${config.log}`);
    return 0;
  }
  const state = await readSupervisorState(config);
  const processes = await ownedProcesses(state, supervisorToken);
  console.log(
    `Whirlwind supervisor: ${processes.length ? "orphaned; socket unavailable" : "stopped"}\nState: ${config.data}`,
  );
  if (!processes.length && !process.env.WHIRLWIND_DATA_DIR) await reportPreParityState(config.data);
  return 1;
}

export async function stopSupervisor() {
  const config = await localConfiguration();
  return withLock({ directory: config.commandDirectory }, () => stopLocked(config));
}

async function stopLocked(config) {
  if (await isHealthy(config)) {
    const state = await readSupervisorState(config);
    try {
      await request(config, "supervisor.stop");
    } catch (error) {
      if (!/connect|socket|closed/i.test(error.message)) throw error;
    }
    const deadline = Date.now() + 15_000;
    // Closing IPC begins shutdown; it does not prove process-tree cleanup.
    // Keep ownership state until both the socket and token-owned processes end.
    let pending;
    do {
      const [socketActive, processes] = await Promise.all([
        socketIsActive(config.socket),
        ownedProcesses(state, supervisorToken),
      ]);
      pending = socketActive || processes.length > 0;
      if (pending) await wait(100);
    } while (pending && Date.now() < deadline);
    if (pending) throw new Error(`Supervisor did not stop. Inspect ${config.log}`);
    await rm(config.state, { force: true });
    console.log("Whirlwind supervisor stopped.");
    return 0;
  }
  const legacyStateFile = join(config.commandDirectory, "state.json");
  const legacyState = await readLegacyState(legacyStateFile);
  if (legacyState && (await ownedProcesses(legacyState)).length) {
    return stopLegacyLauncher(legacyStateFile, join(config.commandDirectory, "whirlwind.log"));
  }
  const state = await readSupervisorState(config);
  const processes = await ownedProcesses(state, supervisorToken);
  if (processes.length) {
    signal(state.pid, "SIGTERM");
    if (!(await drainOwnedProcesses(state, processes, supervisorToken)))
      throw new Error(`Managed supervisor remains active. Inspect ${config.log}`);
  }
  await rm(config.state, { force: true });
  console.log("Whirlwind supervisor already stopped.");
  return 0;
}

export async function restartSupervisor() {
  const config = await localConfiguration();
  await rejectInspectionOnlyState(config.data);
  return withLock({ directory: config.commandDirectory }, async () => {
    await stopLocked(config);
    return startLocked(config);
  });
}
