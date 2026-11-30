import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

const exec = promisify(execFile);
const root = fileURLToPath(new URL("..", import.meta.url));
const entry = fileURLToPath(new URL("../bin/whirlwind", import.meta.url));

function mockSupervisor(scenario) {
  net.createConnection = () => {
    const socket = new Duplex({
      read() {},
      write(chunk, encoding, callback) {
        assert.equal(chunk.at(-1), 10);
        const request = JSON.parse(chunk.toString("utf8"));
        assert.equal(request.operation, "inspect.memory");
        const requestID = scenario === "wrong ID" ? "other" : request.request_id;
        const message = {
          request_id: requestID,
          result: { note: "café ✅" },
        };
        const frame = () => Buffer.from(JSON.stringify(message) + "\n");
        if (scenario === "at limit" || scenario === "over limit") {
          const size = 1_048_576 + Number(scenario === "over limit");
          const padding = size - frame().length;
          message.result.note += "é".repeat(Math.floor(padding / 2)) + "x".repeat(padding % 2);
          assert.equal(frame().length, size);
        }
        const reply = frame();
        const split = reply.indexOf(Buffer.from("é")) + 1;
        setImmediate(() => {
          socket.push(reply.subarray(0, split));
          if (scenario === "missing newline") {
            socket.push(reply.subarray(split, -1));
            socket.emit("timeout");
          } else if (scenario === "trailing bytes") {
            socket.push(Buffer.concat([reply.subarray(split), Buffer.from([0xc3])]));
          } else {
            socket.push(reply.subarray(split));
          }
        });
        callback();
      },
    });
    socket.setTimeout = (_ms, callback) => socket.once("timeout", callback);
    process.nextTick(() => socket.emit("connect"));
    return socket;
  };
  syncBuiltinESMExports();
}

function memoryList(scenario) {
  // Replace only the connection inside the child process that runs the shipped launcher.
  const preload = `
    import assert from "node:assert/strict";
    import { syncBuiltinESMExports } from "node:module";
    import net from "node:net";
    import { Duplex } from "node:stream";
    (${mockSupervisor.toString()})(${JSON.stringify(scenario)});
  `;
  const url = "data:text/javascript," + encodeURIComponent(preload);
  return exec(process.execPath, ["--import", url, entry, "memory", "list", "fixture", "code"], {
    env: { ...process.env, WHIRLWIND_ROOT: root, WHIRLWIND_DATA_DIR: root },
    maxBuffer: 2 * 1024 * 1024,
    timeout: 5_000,
  });
}

test("memory list preserves UTF-8 split across supervisor reply chunks", async () => {
  const { stdout } = await memoryList("split UTF-8");
  assert.deepEqual(JSON.parse(stdout), { note: "café ✅" });
});

test("memory list accepts a supervisor reply of exactly 1 MiB", async () => {
  const { stdout } = await memoryList("at limit");
  const { note } = JSON.parse(stdout);
  assert.match(note, /^café ✅é+x?$/);
  assert.ok(Buffer.byteLength(note) > note.length);
});

test("memory list rejects a multibyte supervisor reply one byte over 1 MiB", async () => {
  await assert.rejects(memoryList("over limit"), { code: 1, stderr: /exceeded 1 MiB/ });
});

test("memory list waits for the supervisor reply newline", async () => {
  await assert.rejects(memoryList("missing newline"), { code: 1, stderr: /response timed out/ });
});

test("memory list rejects trailing non-JSON bytes in the reply chunk", async () => {
  await assert.rejects(memoryList("trailing bytes"), { code: 1, stderr: /Whirlwind:.*JSON/ });
});

test("memory list rejects a supervisor reply with the wrong request ID", async () => {
  await assert.rejects(memoryList("wrong ID"), { code: 1, stderr: /request_id mismatch/ });
});
