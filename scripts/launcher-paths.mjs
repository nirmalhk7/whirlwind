import { constants } from "node:fs";
import { access, realpath, stat } from "node:fs/promises";
import { homedir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

// Shared by the supervisor and dashboard.
// Relative overrides resolve against the real install or checkout directory.
export async function launcherPaths(env = process.env) {
  const root = await realpath(
    env.WHIRLWIND_ROOT || dirname(dirname(fileURLToPath(import.meta.url))),
  );
  return {
    root,
    data: resolve(
      root,
      env.WHIRLWIND_DATA_DIR || join(homedir(), ".local/share/whirlwind/parity-v1"),
    ),
    settings: resolve(root, env.WHIRLWIND_SETTINGS_FILE || "settings.yaml"),
  };
}

// An incomplete release must fail as a release, even if Go happens to be installed.
export async function releaseCommand(root, command) {
  try {
    await access(join(root, "WHIRLWIND_RELEASE"));
  } catch (error) {
    if (error.code === "ENOENT") return null;
    throw error;
  }
  const binary = join(root, command);
  try {
    if ((await stat(binary)).isFile()) {
      await access(binary, constants.X_OK);
      return binary;
    }
  } catch (error) {
    if (!["ENOENT", "EACCES"].includes(error.code)) throw error;
  }
  throw new Error(
    `Release command ${binary} is missing or not executable. Re-extract the Whirlwind archive.`,
  );
}
