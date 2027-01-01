import {
  startSupervisor,
  stopSupervisor,
  restartSupervisor,
  supervisorStatus,
} from "./local-supervisor.mjs";
import { launcherPaths, releaseCommand } from "./launcher-paths.mjs";
import { serializePortableEvidence, verifyPortableEvidence } from "./launcher-evidence.mjs";
import { dashboard } from "./launcher-dashboard.mjs";
import { logs } from "./launcher-logs.mjs";
import { localConfiguration, request } from "./local-supervisor.mjs";
import { execFile, spawn } from "node:child_process";
import { open } from "node:fs/promises";
import { resolve } from "node:path";
import { promisify } from "node:util";

const exec = promisify(execFile);
const help = `Usage: whirlwind <command>

  dashboard Open the local terminal dashboard
  start     Start the durable local supervisor
  status    Show supervisor health and state path
  stop      Stop the local supervisor
  restart   Restart the local supervisor
  doctor    Check local supervisor prerequisites
  deps prepare PROJECT --commit SHA  Prepare locked npm dependencies
  setup     Install the local MiniLM model for cosine screening
  state backup NEW_DIRECTORY
  state restore BACKUP_DIRECTORY NEW_DIRECTORY
  state storage Show disk usage and preview retention
  logs [--follow] [--raw] Show structured logs, with optional live updates or raw output
  onboard [--json] [--smoke ID --approve FINGERPRINT --image IMAGE@sha256:DIGEST] PROJECT
  policy preview PROJECT FILE
  policy approve PROJECT FILE VERSION HASH
  memory list PROJECT ROLE
  memory inspect PROJECT ROLE ATTEMPT
  memory remember PROJECT ROLE ATTEMPT TEXT
  memory propose PROJECT ROLE ATTEMPT TEXT
  memory validate PROJECT ROLE ATTEMPT VERSION
  memory disable PROJECT ROLE ATTEMPT VERSION
  memory rollback PROJECT ROLE ATTEMPT VERSION
  memory clear PROJECT ROLE
  PLAN is the eight-digit CRC32.
  inspect PLAN
  trace PLAN VERSION COMMIT PATH old|new LINE [--hunk]
  eval coding-efficiency FILE
  evidence scope PLAN VERSION COMMIT
  evidence export PLAN VERSION COMMIT
  evidence verify BUNDLE ARTIFACT_DIR BUNDLE_SHA256 DELIVERED_COMMIT CANDIDATE_COMMIT

The dashboard is available with ./bin/whirlwind dashboard.
The supervisor uses a private local socket; it starts no browser or UI server.
`;

export async function runCLI(args) {
  const helpRequested =
    !args.length || (args.length === 1 && ["--help", "-h", "help"].includes(args[0]));
  if (helpRequested) console.log(help);
  const policyRequested = args[0] === "policy";
  const onboardRequested = args[0] === "onboard";
  const setupRequested = args[0] === "setup" && args.length === 1;
  const memoryRequested = args[0] === "memory";
  const codingEfficiencyRequested = args[0] === "eval" && args[1] === "coding-efficiency";
  const inspectRequested = args[0] === "inspect";
  const traceRequested = args[0] === "trace";
  const evidenceRequested = args[0] === "evidence";
  const logFlags = args.slice(1);
  const logsRequested =
    args[0] === "logs" &&
    new Set(logFlags).size === logFlags.length &&
    logFlags.every((flag) => flag === "--follow" || flag === "--raw");
  const valid =
    args[0] === "deps" ||
    policyRequested ||
    onboardRequested ||
    setupRequested ||
    memoryRequested ||
    traceRequested ||
    codingEfficiencyRequested ||
    inspectRequested ||
    args[0] === "state" ||
    evidenceRequested ||
    logsRequested ||
    (args.length === 1 &&
      ["dashboard", "start", "status", "stop", "restart", "doctor"].includes(args[0]));
  if (!helpRequested && !valid) console.error(help);
  if (helpRequested || !valid) return helpRequested ? 0 : 1;
  if (!["darwin", "linux"].includes(process.platform))
    throw new Error("Whirlwind launcher supports macOS and Linux.");
  if (onboardRequested) return onboard(args.slice(1));
  if (args[0] === "deps") {
    const { root } = await launcherPaths();
    return runLocalCommand(root, "whirlwind", args);
  }
  if (setupRequested) {
    const { root } = await launcherPaths();
    return runLocalCommand(root, "whirlwind", ["setup"]);
  }
  if (policyRequested) return projectPolicy(args.slice(1));
  if (memoryRequested) return projectMemory(args.slice(1));
  if (codingEfficiencyRequested) {
    const { codingEfficiency } = await import("./coding-efficiency.mjs");
    return codingEfficiency(args.slice(2));
  }
  if (inspectRequested) return inspectTask(args.slice(1));
  if (traceRequested) return traceDelivery(args.slice(1));
  if (args[0] === "state") return localState(args.slice(1));
  if (evidenceRequested) return portableEvidence(args.slice(1));
  const commands = {
    dashboard,
    start: startSupervisor,
    status: supervisorStatus,
    stop: stopSupervisor,
    restart: restartSupervisor,
    doctor,
    logs: () => logs({ follow: logFlags.includes("--follow"), raw: logFlags.includes("--raw") }),
  };
  return commands[args[0]]();
}

async function localState(args) {
  const [action, first, second] = args;
  const backup = action === "backup" && args.length === 2 && first;
  const restore = action === "restore" && args.length === 3 && first && second;
  const storage = action === "storage" && args.length === 1;
  if (!backup && !restore && !storage)
    throw new Error(
      "Use state backup NEW_DIRECTORY, state restore BACKUP_DIRECTORY NEW_DIRECTORY, or state storage",
    );
  const { root, data } = await launcherPaths();
  if (storage) return runLocalCommand(root, "whirlwind", ["state", action, data]);
  const source = backup ? data : resolve(first);
  const destination = resolve(backup ? first : second);
  return runLocalCommand(root, "whirlwind", ["state", action, source, destination]);
}

async function onboard(args) {
  const { root } = await launcherPaths();
  // Preserve the caller's working directory for relative repository arguments.
  return runLocalCommand(root, "whirlwind-onboard", args, {
    ...process.env,
    WHIRLWIND_ONBOARD_CALLER: process.cwd(),
  });
}

async function runLocalCommand(root, command, args, env = process.env) {
  const bundled = await releaseCommand(root, command);
  return new Promise((resolveExit, reject) => {
    const child = spawn(bundled || "go", bundled ? args : ["run", `./cmd/${command}`, ...args], {
      cwd: root,
      env,
      stdio: "inherit",
    });
    child.once("error", reject);
    child.once("exit", (code) => resolveExit(code ?? 1));
  });
}

async function projectMemory(args) {
  const [action, project, role, attempt, value] = args;
  const record = ["remember", "propose"].includes(action) && args.length === 5 && attempt && value;
  const inspect = action === "inspect" && args.length === 4 && attempt;
  const version = Number(value);
  const candidateMutation =
    ["disable", "rollback", "validate"].includes(action) &&
    args.length === 5 &&
    attempt &&
    /^[1-9]\d*$/.test(value) &&
    Number.isSafeInteger(version);
  if (
    !project ||
    !["ideate", "plan", "code", "review"].includes(role) ||
    (!record &&
      !inspect &&
      !candidateMutation &&
      !(["list", "clear"].includes(action) && args.length === 3))
  ) {
    throw new Error(
      "Use memory list or clear PROJECT ROLE, inspect PROJECT ROLE ATTEMPT, remember or propose PROJECT ROLE ATTEMPT TEXT, or validate, disable or rollback PROJECT ROLE ATTEMPT VERSION",
    );
  }
  const config = await localConfiguration();
  const scope = { project_id: project, resource_id: role };
  if (candidateMutation) {
    const { result } = await request(config, `memory.${action}`, {
      ...scope,
      expected_version: version,
      payload: { attempt_id: attempt },
    });
    console.log(JSON.stringify(result, null, 2));
    return 0;
  }
  const { result: memory } = await request(config, "inspect.memory", scope);
  let result = memory;
  if (inspect) {
    const candidate = memory.candidates?.find((entry) => entry.attempt_id === attempt);
    if (!candidate)
      throw new Error("No memory candidate for that attempt in this project and role");
    result = { version: memory.version, candidate };
  } else if (action === "clear") {
    ({ result } = await request(config, "memory.clear", {
      ...scope,
      expected_version: memory.version,
    }));
  } else if (record) {
    if (!memory.enabled)
      throw new Error(
        "Project memory requires an approved external policy with project_memory enabled",
      );
    ({ result } = await request(config, `memory.${action}`, {
      ...scope,
      expected_version: memory.version,
      content_hash: memory.policy_hash,
      payload: { attempt_id: attempt, note: value },
    }));
  }
  console.log(JSON.stringify(result, null, 2));
  return 0;
}

async function projectPolicy(args) {
  const [action, project, file, version, hash] = args;
  const preview = action === "preview" && args.length === 3;
  const approve =
    action === "approve" &&
    args.length === 5 &&
    /^[1-9]\d*$/.test(version) &&
    Number.isSafeInteger(Number(version)) &&
    /^[0-9a-f]{64}$/.test(hash);
  if ((!preview && !approve) || !project || !file)
    throw new Error("Use policy preview PROJECT FILE or policy approve PROJECT FILE VERSION HASH");
  const document = await open(file, "r");
  let content;
  try {
    if (!(await document.stat()).isFile()) throw new Error("Managed policy must be a regular file");
    const buffer = Buffer.alloc(64 * 1024 + 1);
    let length = 0;
    while (length < buffer.length) {
      const { bytesRead } = await document.read(buffer, length, buffer.length - length);
      if (bytesRead === 0) break;
      length += bytesRead;
    }
    if (length === buffer.length) throw new Error("Managed policy exceeds 64 KiB");
    content = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(
      buffer.subarray(0, length),
    );
  } finally {
    await document.close();
  }
  const { result } = await request(await localConfiguration(), `project.policy.${action}`, {
    project_id: project,
    expected_version: approve ? Number(version) : undefined,
    content_hash: approve ? hash : undefined,
    payload: { content },
  });
  if (preview) {
    console.log(
      `Project ${result.project_id}\nCheckout ${result.path}\nVersion ${result.version}\nSHA256 ${result.hash}\n\n${content}`,
    );
  } else {
    console.log(
      `Approved policy ${result.hash} for project ${result.project_id} at version ${result.version}.`,
    );
  }
  return 0;
}

async function doctor() {
  const config = await localConfiguration();
  const bundled = await releaseCommand(config.root, "whirlwind");
  console.log(
    `${bundled ? "Release" : "Checkout"}: ${config.root}\nData: ${config.data}\nSettings: ${config.settings}\nSupervisor socket: ${config.socket}`,
  );
  console.log(
    bundled
      ? "UNCHECKED Supervisor readiness (startup and private socket)"
      : "UNCHECKED Supervisor readiness (startup, verifier build and private socket)",
  );
  console.log("UNCHECKED Native execution readiness (sandbox and provider)");
  if (bundled) {
    for (const command of ["whirlwind-dashboard", "whirlwind-verify", "whirlwind-onboard"])
      await releaseCommand(config.root, command);
    console.log("OK Bundled Whirlwind commands present and executable");
  } else {
    try {
      const { stdout } = await exec("go", ["version"], { cwd: config.root, timeout: 15000 });
      console.log(`OK Go toolchain: ${stdout.trim()}`);
    } catch {
      console.error("FAIL Go toolchain unavailable; install the Go version required by go.mod.");
      return 1;
    }
  }
  try {
    const args = ["--check-prerequisites", "--data", config.data, "--settings", config.settings];
    const { stdout } = await exec(
      bundled || "go",
      bundled ? args : ["run", "./cmd/whirlwind", ...args],
      { cwd: config.root, timeout: 300_000 },
    );
    console.log(stdout.trim());
  } catch (error) {
    if (error.stdout?.trim()) console.log(error.stdout.trim());
    console.error(
      `FAIL Local supervisor prerequisite check: ${error.stderr?.trim() || error.message}`,
    );
    return 1;
  }
  return 0;
}

function requirePlanCRC32(plan) {
  if (!/^[0-9a-f]{8}$/i.test(plan ?? "")) {
    throw new Error("PLAN must be an eight-digit CRC32");
  }
}

function publicPlanResult(result, tag) {
  if (!result.plan_id) return result;
  const plan = result.plan_id;
  const view = { ...result, plan_id: tag };
  for (const field of ["reason", "blocker", "next_action"]) {
    if (typeof view[field] === "string" && plan !== tag) {
      view[field] = view[field].replaceAll(plan, "<legacy-plan-id>");
    }
  }
  return view;
}

async function inspectTask(args) {
  if (args.length !== 1) throw new Error("Use inspect PLAN");
  requirePlanCRC32(args[0]);
  const { result } = await request(await localConfiguration(), "inspect.recovery", {
    plan_id: args[0],
  });
  let finalization;
  let finalizationError;
  if (result.stage === "complete") {
    try {
      ({ result: finalization } = await request(
        await localConfiguration(),
        "finalization.inspect",
        {
          plan_id: args[0],
        },
      ));
    } catch (error) {
      finalizationError = error.message;
    }
  }
  console.log(
    JSON.stringify(
      inspectionWithPushPreview(result, finalization, finalizationError, args[0].toLowerCase()),
      null,
      2,
    ),
  );
  return 0;
}

export function inspectionWithPushPreview(
  recovery,
  finalization,
  error = "",
  tag = recovery.idea_crc32,
) {
  const view = tag ? publicPlanResult(recovery, tag) : recovery;
  if (view.stage !== "complete") return view;
  if (finalization?.push_preview) {
    const preview = { ...finalization.push_preview };
    if (tag && recovery.plan_id !== tag && preview.branch?.includes(recovery.plan_id)) {
      delete preview.branch;
      preview.legacy_branch = true;
    }
    return { ...view, push_preview: preview };
  }
  if (error) {
    return {
      ...view,
      push_preview: {
        supported: false,
        reason: `Finalization inspection unavailable: ${tag ? error.replaceAll(recovery.plan_id, "<legacy-plan-id>") : error}`,
      },
    };
  }
  return view;
}

async function traceDelivery(args) {
  const [plan, version, commit, path, side, line] = args;
  const hunk = args.length === 7 && args[6] === "--hunk";
  const positiveInteger = (value) =>
    /^[1-9]\d*$/.test(value) && Number.isSafeInteger(Number(value));
  if (
    (args.length !== 6 && !hunk) ||
    !plan ||
    !positiveInteger(version) ||
    !/^(?:[0-9a-f]{40}|[0-9a-f]{64})$/.test(commit) ||
    !path ||
    !["old", "new"].includes(side) ||
    !positiveInteger(line)
  ) {
    throw new Error("Use trace PLAN VERSION COMMIT PATH old|new LINE [--hunk]");
  }
  requirePlanCRC32(plan);
  const { result } = await request(await localConfiguration(), "inspect.flight", {
    plan_id: plan,
    expected_version: Number(version),
    payload: { commit, path, side, line: Number(line), hunk },
  });
  console.log(JSON.stringify(publicPlanResult(result, plan.toLowerCase()), null, 2));
  return 0;
}

async function portableEvidence(args) {
  const [action, ...fields] = args;
  if (action === "verify" && fields.length === 5) {
    const result = await verifyPortableEvidence(...fields);
    console.log(JSON.stringify(result, null, 2));
    return result.status === "matched" ? 0 : 1;
  }
  const [plan, version, commit] = fields;
  if (
    !["export", "scope"].includes(action) ||
    fields.length !== 3 ||
    !plan ||
    !/^[1-9]\d*$/.test(version) ||
    !Number.isSafeInteger(Number(version)) ||
    !/^(?:[0-9a-f]{40}|[0-9a-f]{64})$/.test(commit)
  ) {
    throw new Error(
      "Use evidence scope|export PLAN VERSION COMMIT or evidence verify BUNDLE ARTIFACT_DIR BUNDLE_SHA256 DELIVERED_COMMIT CANDIDATE_COMMIT",
    );
  }
  requirePlanCRC32(plan);
  if (action === "scope") {
    const { result } = await request(await localConfiguration(), "inspect.scope", {
      plan_id: plan,
      expected_version: Number(version),
      payload: { commit },
    });
    console.log(JSON.stringify(result, null, 2));
    return result.status === "available" ? 0 : 1;
  }
  const { result } = await localConfiguration()
    .then((config) =>
      request(config, "inspect.evidence", {
        plan_id: plan,
        expected_version: Number(version),
        payload: { commit },
      }),
    )
    .catch((error) => {
      if (/ambiguous idea CRC32|unknown idea CRC32|has no plan yet/.test(error.message))
        throw error;
      throw new Error("Could not request portable evidence from the local supervisor");
    });
  console.log(serializePortableEvidence(result, Number(version), commit));
  return result.status === "available" ? 0 : 1;
}
