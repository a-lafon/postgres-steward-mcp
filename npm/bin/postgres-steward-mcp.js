#!/usr/bin/env node
// Runs the binary of the platform package npm installed as an optional dependency.
const { spawn } = require("node:child_process");

const pkg = `postgres-steward-mcp-${process.platform}-${process.arch}`;
let bin;
try {
  bin = require.resolve(`${pkg}/bin/postgres-steward-mcp${process.platform === "win32" ? ".exe" : ""}`);
} catch {
  console.error(
    `postgres-steward-mcp: no binary for ${process.platform} ${process.arch} (package ${pkg} is not installed).\n` +
      "Other ways to install: https://github.com/a-lafon/postgres-steward-mcp#install",
  );
  process.exit(1);
}
// Before the server starts: a signal sent to this process alone would end it and leave the server running.
for (const signal of ["SIGTERM", "SIGHUP"]) process.on(signal, () => child.kill(signal));
// Ctrl-C reaches both processes: sent again, it would interrupt setup while it puts back what it has changed.
process.on("SIGINT", () => {});
// The variable tells setup to register this npm package (npx) rather than the path of a cached binary.
const child = spawn(bin, process.argv.slice(2), {
  stdio: "inherit",
  env: { ...process.env, POSTGRES_STEWARD_MCP_LAUNCHER: "npm" },
});
child.on("error", (err) => { throw err; });
child.on("exit", (code) => process.exit(code ?? 1));
