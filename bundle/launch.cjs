"use strict";

const fs = require("node:fs");
const path = require("node:path");
const { spawn } = require("node:child_process");

function start() {
  const root = process.argv[2];
  if (process.argv.length !== 3 || !root || !path.isAbsolute(root) ||
      !fs.statSync(root).isDirectory()) {
    throw new Error("Choose one existing workspace folder using an absolute path.");
  }
  const system = { win32: "windows", linux: "linux", darwin: "darwin" }[process.platform];
  const arch = { x64: "amd64", arm64: "arm64" }[process.arch];
  if (!system || !arch) throw new Error("Unsupported system or CPU.");
  const exe = system === "windows" ? "q0.exe" : "q0";
  const binary = path.join(__dirname, system + "-" + arch, exe);
  // The extension never delegates to a provider. Keep session selection
  // and the environment required by the isolated Python AST parser.
  const env = Object.create(null);
  for (const name of ["PATH", "SystemRoot", "WINDIR", "LOCALAPPDATA", "APPDATA", "HOME", "XDG_CONFIG_HOME", "LANG",
                      "TEMP", "TMP", "TMPDIR", "Q0_SESSION", "CODEX_THREAD_ID"]) {
    if (process.env[name] !== undefined) env[name] = process.env[name];
  }
  const proc = spawn(binary, ["mcp", "-root", root, "-provider", "off"],
    { env, cwd: path.dirname(binary), stdio: "inherit", windowsHide: true });
  for (const signal of ["SIGTERM", "SIGINT"]) {
    process.once(signal, () => proc.kill(signal));
  }
  proc.on("error", err => {
    console.error("Cannot launch q0:", err.message);
    process.exitCode = 1;
  });
  proc.on("exit", code => { process.exitCode = code ?? 1; });
}

try {
  start();
} catch (err) {
  console.error("Cannot launch q0:", err.message);
  process.exitCode = 1;
}
