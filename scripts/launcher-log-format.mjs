const sessionHeader = /^(\d{4}-\d\d-\d\dT\S+) (run=\S+(?: seq=\d+)?) (stype=[\w./-]+)(?: (.*))?$/;
const legacyHeader = /^(\d{4}\/\d\d\/\d\d \d\d:\d\d:\d\d(?:\.\d+)?) (.*)$/;
const legacyCommand = /^(command .*?) (operation=.*)$/;
const levelColors = new Map([
  ["DEBUG", 90],
  ["INFO", 32],
  ["WARN", 33],
  ["WARNING", 33],
  ["ERROR", 31],
  ["FATAL", 31],
]);

function field(key, value) {
  return /^[\w./-]+$/.test(value) ? key + "=" + value : key + "=" + JSON.stringify(value);
}

function jsonRecord(line) {
  if (!line.startsWith("{")) return;
  try {
    const record = JSON.parse(line);
    if (record && typeof record === "object") return record;
  } catch {
    // Tool output can start with a brace without being JSON.
  }
}

function runStatusColor(status) {
  if (["failed", "error"].includes(status)) return 31;
  if (["cancelled", "canceled", "blocked"].includes(status)) return 33;
  if (["complete", "completed", "succeeded"].includes(status)) return 32;
  return 36;
}

const unavailableDetails = 'message="Run details unavailable"';

function detailPreview(value) {
  const chars = Array.from(value);
  return chars.length > 160 ? chars.slice(0, 160).join("") + "…" : value;
}

function runDetails(details) {
  const run = details?.run ?? {};
  const task = details?.task ?? {};
  const tag = details?.idea_crc32 || task.idea_crc32;
  const publicText = (value) =>
    tag && run.plan_id && typeof value === "string"
      ? value.replaceAll(run.plan_id, "<legacy-plan-id>")
      : value;
  const fields = [];
  for (const [key, value] of [
    ["status", run.status],
    ["role", run.role],
    ["provider", run.provider],
    ["model", run.resolved_model || run.model],
    ["idea_crc32", tag],
    ["idea_crc32s", Array.isArray(details?.idea_crc32s) ? details.idea_crc32s.join(",") : ""],
    ["plan_id", tag ? undefined : run.plan_id],
    ["plan_version", task.plan_version > 0 ? task.plan_version : undefined],
    ["plan_stage", task.stage],
    ["branch", publicText(task.branch)],
  ]) {
    if (value && (typeof value === "string" || Number.isInteger(value))) {
      fields.push(field(key, value));
    }
  }
  if (Array.isArray(details?.questions)) {
    fields.push(field("pending_question_sets", details.questions.length));
  }
  const nextAction = task.handoff?.next_action;
  if (typeof nextAction === "string" && nextAction) {
    fields.push(field("next_action", detailPreview(publicText(nextAction))));
  }
  const message = run.error || task.error;
  if (typeof message === "string" && message) {
    fields.push(field("error", detailPreview(publicText(message))));
  }
  return fields.join(" ") || unavailableDetails;
}

function publicCompactDetails(payload) {
  if (!payload.includes("idea_crc32=") || !payload.includes("plan_id=")) return payload;
  const fields = payload.match(/[^ =]+=(?:"(?:[^"\\]|\\.)*"|[^ ]+)/g) ?? [];
  const tag = fields.find((field) => field.startsWith("idea_crc32="));
  const plan = fields.find((field) => field.startsWith("plan_id="));
  if (!tag || !plan) return payload;
  const id = plan.slice("plan_id=".length);
  return fields
    .filter((field) => field !== plan)
    .map((field) =>
      /^(branch|error|next_action)=/.test(field) ? field.replaceAll(id, "<legacy-plan-id>") : field,
    )
    .join(" ");
}

function sessionPayload(type, payload, paint) {
  const data = payload.match(/^(truncated=true )?data=(.*)$/);
  if (type === "stype=run/details") {
    const prefix = payload.startsWith("truncated=true ") ? "truncated=true " : "";
    let summary = data
      ? runDetails(jsonRecord(data[2]))
      : publicCompactDetails(payload.slice(prefix.length));
    if (!summary || summary.startsWith("message=")) summary = unavailableDetails;
    return (
      prefix +
      summary.replace(/^status=([\w./-]+)(?= |$)/, (token, status) =>
        paint(runStatusColor(status), token),
      )
    );
  }
  if (type === "stype=session/update") {
    // ACP tool frames can include file contents in provider metadata.
    const update = data && jsonRecord(data[2])?.params?.update;
    if (["tool_call", "tool_call_update"].includes(update?.sessionUpdate)) {
      const fields = [field("update", update.sessionUpdate)];
      for (const [key, value] of [
        ["tool_call_id", update.toolCallId],
        ["status", update.status],
      ]) {
        if (typeof value === "string" && value) fields.push(field(key, value));
      }
      return (data[1] || "") + fields.join(" ");
    }
    if (payload.startsWith("truncated=true message=")) {
      return 'truncated=true message="Session update payload omitted"';
    }
  }
  return data ? (data[1] || "") + "data=" + JSON.stringify(data[2]) : payload;
}

export function logFormatter(stdout, env = process.env) {
  const force = env.FORCE_COLOR;
  const color = !env.NO_COLOR && force !== "0" && (force || (stdout.isTTY && env.TERM !== "dumb"));
  const paint = (code, text) => (color ? "\x1b[" + code + "m" + text + "\x1b[0m" : text);
  const time = (value) => paint(90, "time=" + JSON.stringify(value));

  return (source, line) => {
    // Keep terminal control bytes from persisted output out of the display.
    line = line
      .replace(/\r$/, "")
      .replace(
        /[\u0000-\u0008\u000b-\u001f\u007f-\u009f]/g,
        (ch) => "\\u" + ch.charCodeAt(0).toString(16).padStart(4, "0"),
      );
    const fields = [paint(34, "source=" + JSON.stringify(source))];
    const session = source.startsWith("run-logs/") && line.match(sessionHeader);
    const legacy = line.match(legacyHeader);
    const record = jsonRecord(line);
    if (session) {
      const [, timestamp, run, type, payload = ""] = session;
      fields.push(time(timestamp), run, paint(36, type));
      if (payload || type === "stype=run/details") {
        fields.push(sessionPayload(type, payload, paint));
      }
    } else if (record) {
      if (typeof record.time === "string") fields.push(time(record.time));
      if (typeof record.level === "string") {
        fields.push(
          paint(levelColors.get(record.level.toUpperCase()) || 36, field("level", record.level)),
        );
      }
      const event = record.event ?? record.type;
      if (typeof event === "string") fields.push(paint(36, field("event", event)));
      const message = record.msg ?? record.message;
      if (typeof message === "string") fields.push("message=" + JSON.stringify(message));
      // Retain the original JSON, including nested fields and integer precision.
      fields.push("data=" + JSON.stringify(line));
    } else {
      if (legacy) fields.push(time(legacy[1]));
      const stream = source.match(/\/streams\/\d+\.(stdout|stderr)$/);
      if (stream) fields.push(paint(36, "stream=" + stream[1]));
      const message = legacy?.[2] ?? line;
      const command = legacy && message.match(legacyCommand);
      fields.push("message=" + JSON.stringify(command ? command[1] : message));
      if (command) fields.push(command[2]);
    }
    return fields.join(" ") + "\n";
  };
}
