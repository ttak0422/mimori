import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

test("model discovery uses CLI initialization without a prompt or persisted session", (t) => {
  const home = fs.mkdtempSync(join(os.tmpdir(), "mimori-models-"));
  t.after(() => fs.rmSync(home, { recursive: true, force: true }));
  const cli = join(home, "claude");
  fs.writeFileSync(
    cli,
    `#!/usr/bin/env node
const fs = require("node:fs");
fs.writeFileSync("args", JSON.stringify(process.argv.slice(2)));
require("node:readline").createInterface({input: process.stdin}).on("line", line => {
  const msg = JSON.parse(line);
  if (msg.type === "user") fs.writeFileSync("sent", "unexpected");
  if (msg.type !== "control_request") return;
  const response = {commands:[], agents:[], account:{}, models:[
    {value:"codename",displayName:"A name",description:"",resolvedModel:"version",
      supportsEffort:true,supportedEffortLevels:["low","high","max"]},
    {value:"none",displayName:"None",description:"",supportsEffort:false,supportedEffortLevels:["high"]},
    {value:"unspecified",displayName:"Older model",description:"",supportsEffort:true}
  ]};
  console.log(JSON.stringify({type:"control_response",response:{
    request_id:msg.request_id, subtype:"success", response
  }}));
});
`,
    { mode: 0o700 },
  );
  const out = execFileSync(
    process.execPath,
    [fileURLToPath(new URL("./models.js", import.meta.url)), cli],
    { cwd: home, env: { HOME: home, PATH: process.env.PATH }, timeout: 7000 },
  );
  assert.deepEqual(JSON.parse(out), [
    { model: "codename", efforts: ["low", "high", "max"] },
    { model: "none" },
    { model: "unspecified" },
  ]);
  assert.ok(!fs.existsSync(join(home, "sent")));
  const args = JSON.parse(fs.readFileSync(join(home, "args")));
  assert.ok(args.includes("--setting-sources=user"));
  assert.ok(args.includes("--strict-mcp-config"));
  assert.ok(args.includes("--no-session-persistence"));
});
