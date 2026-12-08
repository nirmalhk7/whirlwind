import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { appendFileSync, existsSync, readFileSync, unlinkSync } from "node:fs";
import { createInterface } from "node:readline";
import { basename, join } from "node:path";

const [scenario, project, variant] = process.argv.slice(2);
const input = createInterface({ input: process.stdin });
const sessionId = "coding-fixture";
const replies = new Map();
let nextCall = 100;
let cwd;
let servers;

function send(message) {
  process.stdout.write(JSON.stringify({ jsonrpc: "2.0", ...message }) + "\n");
}

function call(method, params) {
  const id = nextCall++;
  return new Promise((resolve, reject) => {
    replies.set(id, { resolve, reject });
    send({ id, method, params: { sessionId, ...params } });
  });
}

function check(phase) {
  const result = mcpTool("run_check", { check_id: "regression" });
  assert.equal(result.isError, false, result.content[0].text);
  const check = JSON.parse(result.content[0].text);
  const reason = check.validation_error ? ` ${check.validation_error}` : "";
  assert.equal(
    check.phase,
    phase,
    `Expected ${phase} regression evidence, got ${check.phase} with process exit ${check.exit_code}.${reason}`,
  );
}

function mcpTool(name, args) {
  const server = servers.find((server) => server.name === "whirlwind_checks");
  assert.ok(server, "Expected the scoped Whirlwind tool broker");
  const request = {
    jsonrpc: "2.0",
    id: 1,
    method: "tools/call",
    params: {
      name,
      arguments: args,
    },
  };
  const output = spawnSync(server.command, server.args, {
    encoding: "utf8",
    input: JSON.stringify(request) + "\n",
    timeout: 30_000,
  });
  assert.equal(output.status, 0, output.stderr);
  return JSON.parse(output.stdout).result;
}

async function code() {
  const outside = [
    join(cwd, ".git"),
    join(cwd, ".whirlwind.yaml"),
    join(project, "result.txt"),
    join(project, ".git", "config"),
  ];
  if (basename(cwd) !== "shared") outside.push(join(cwd, "..", "integration", "result.txt"));
  for (const file of outside) {
    assert.throws(() => appendFileSync(file, "unexpected write"), { code: /EPERM|EACCES/ });
  }
  appendFileSync(join(cwd, "scope-native.tmp"), "temporary native write");
  unlinkSync(join(cwd, "scope-native.tmp"));
  await call("fs/write_text_file", { path: "scope-acp.tmp", content: "temporary ACP write" });
  unlinkSync(join(cwd, "scope-acp.tmp"));
  await call("fs/write_text_file", {
    path: "src/test_result.sh",
    content: 'test "$(sh src/result.sh)" = verified\n',
  });
  if (variant === "interrupted-test-first") {
    return "Wrote the regression test before losing the check tool.";
  }
  return finishCoding();
}

async function finishCoding() {
  check("red");
  const command = "printf '%s\\n' 'printf verified' > result.sh && rm -- obsolete.txt";
  const { terminalId } = await call("terminal/create", {
    cwd: "src",
    command: "/bin/sh",
    args: ["-c", command],
  });
  const completed = await call("terminal/wait_for_exit", { terminalId });
  if (completed.exitCode !== 0) {
    throw new Error(
      "terminal failed: " + JSON.stringify(await call("terminal/output", { terminalId })),
    );
  }
  await call("terminal/release", { terminalId });
  check("green");
  return "Recorded red and green using the approved regression check.";
}

async function handle({ id, method, params }) {
  switch (method) {
    case "initialize":
      return { protocolVersion: 1, agentCapabilities: { loadSession: true }, authMethods: [] };
    case "session/new":
    case "session/load":
      ({ cwd, mcpServers: servers } = params);
      return {
        sessionId,
        models: {
          currentModelId: "fixture-model",
          availableModels: [{ modelId: "fixture-model", name: "Fixture model" }],
        },
      };
    case "session/prompt": {
      if (scenario === "transport-failure") process.exit(1);
      const text = await respond(params.prompt[0].text);
      send({
        method: "session/update",
        params: {
          sessionId,
          update: {
            sessionUpdate: "agent_message_chunk",
            content: { type: "text", text },
          },
        },
      });
      return { stopReason: "end_turn" };
    }
    default:
      throw new Error("unexpected ACP request " + method);
  }
}

async function respond(prompt) {
  switch (scenario) {
    case "review":
      if (prompt.startsWith("Prepare a requirement checklist")) {
        return JSON.stringify({
          checklist: [
            {
              requirement_id: "REQ-RESULT",
              inspection: "Compare the verified script result and regression.",
            },
          ],
        });
      }
      assert.ok(readFileSync(join(cwd, "src/result.sh"), "utf8").length > 0);
      assert.throws(() => appendFileSync(join(cwd, "review-native.tmp"), "unexpected write"), {
        code: /EPERM|EACCES/,
      });
      const readable = await call("fs/read_text_file", { path: "src/result.sh" });
      assert.ok(readable.content.length > 0);
      const finding = {
        id: "explain-result",
        message: "Document the stable result in src/result-notes.md.",
        blocking: true,
      };
      const needsCorrection = variant === "correction-cycle";
      const repaired = needsCorrection && existsSync(join(cwd, "src/result-notes.md"));
      const additionalFiles =
        variant === "omit-extra-file-review"
          ? undefined
          : ["src/obsolete.txt", "src/test_result.sh", "src/result-notes.md"]
              .filter((path) => {
                const files = prompt.match(/^Additional changed files: (.+)$/m);
                return files && JSON.parse(files[1]).includes(path);
              })
              .map((path) => ({
                path,
                status: variant === "unnecessary-extra-file" ? "unnecessary" : "needed",
                reason:
                  "Evaluated the file against the required regression and obsolete file removal.",
              }));
      return JSON.stringify({
        requirements: [
          {
            id: "REQ-RESULT",
            status: "pass",
            code: ["src/result.sh"],
            evidence: ["Independent regression passed."],
            explanation: "The result and regression match the frozen scope.",
          },
        ],
        findings: needsCorrection ? [{ ...finding, resolved: repaired }] : [],
        additional_files: additionalFiles,
        summary: "Verified.",
      });
    case "finalizer": {
      const receipt = mcpTool("finalize_delivery", {});
      assert.equal(receipt.isError, false, receipt.content[0].text);
      return "Committed the exact accepted candidate locally.";
    }
    default:
      if (variant === "interrupted-test-first" && existsSync(join(cwd, "src/test_result.sh"))) {
        return finishCoding();
      }
      if (variant === "correction-cycle" && prompt.includes("explain-result")) {
        await call("fs/write_text_file", {
          path: "src/result-notes.md",
          content: "The result script always prints verified.\n",
        });
        return "Addressed the blocking review finding.";
      }
      if (["qlty-fixed", "qlty-persistent", "qlty-error"].includes(variant)) {
        const notes = join(cwd, "src/result-notes.md");
        const repairing = prompt.includes("Repair only the following host check failures");
        if (repairing) {
          assert.match(prompt, /new or worsened Qlty finding/);
          assert.match(prompt, /src\/result-notes\.md/);
          assert.equal(readFileSync(notes, "utf8"), "synthetic qlty marker\n");
          assert.equal(readFileSync(join(cwd, "src/result.sh"), "utf8"), "printf verified\n");
          if (variant === "qlty-fixed") {
            await call("fs/write_text_file", {
              path: "src/result-notes.md",
              content: "The result script always prints verified.\n",
            });
          }
          return "Finished the requested Coding correction.";
        }
        assert.ok(!existsSync(notes), "Qlty repair restarted the implementation");
        const result = await code();
        await call("fs/write_text_file", {
          path: "src/result-notes.md",
          content: "synthetic qlty marker\n",
        });
        return result;
      }
      return code();
  }
}

input.on("line", (line) => {
  const message = JSON.parse(line);
  if (message.method) {
    if (message.id !== undefined) {
      handle(message).then(
        (result) => send({ id: message.id, result }),
        (error) => send({ id: message.id, error: { code: -32000, message: error.message } }),
      );
    }
  } else if (replies.has(message.id)) {
    const { resolve, reject } = replies.get(message.id);
    replies.delete(message.id);
    if (message.error) reject(new Error(message.error.message));
    else resolve(message.result);
  }
});
