// The scoped local tool gateway is independent of nono's filtered public proxy.
// It receives only an ephemeral tool capability, never the host broker secret.
import { readFile } from "node:fs/promises";
import { join } from "node:path";

const proxy =
  process.env.WHIRLWIND_TOOL_PROXY ||
  (process.env.HOME &&
    (await readFile(join(process.env.HOME, ".whirlwind-tool-proxy"), "utf8").catch(() => "")));
if (!proxy) throw new Error("Scoped tool gateway unavailable");
process.env.HTTP_PROXY = proxy;
process.env.http_proxy = proxy;
await import("../openshell/mcp-stdio.mjs");
