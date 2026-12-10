#!/usr/bin/env node
// SPDX-License-Identifier: AGPL-3.0-or-later
// Starts the inkweave binary built for this computer. stdin and stdout carry
// the MCP protocol, so they are handed to the binary untouched.
'use strict';
const { spawn } = require('node:child_process');
const fs = require('node:fs');
const path = require('node:path');

const os = { darwin: 'darwin', linux: 'linux', win32: 'windows' }[process.platform];
const arch = { x64: 'amd64', arm64: 'arm64' }[process.arch];
const bin = path.join(__dirname, 'bin', `inkweave-${os}-${arch}${os === 'windows' ? '.exe' : ''}`);
if (!os || !arch || !fs.existsSync(bin)) {
  console.error(`inkweave: no binary for ${process.platform}/${process.arch}`);
  process.exit(1);
}
if (os !== 'windows') {
  try { fs.chmodSync(bin, 0o755); } catch { /* read-only install: already executable or spawn reports it */ }
}

const child = spawn(bin, process.argv.slice(2), { stdio: 'inherit', windowsHide: true });
// Forward stop signals to the server, then exit the way it did. The handlers are
// removed before re-raising its signal, or the re-raised signal would be caught
// again and the launcher would never exit (Ctrl+C under npx did nothing).
const signals = ['SIGINT', 'SIGTERM', 'SIGHUP'];
const forward = (sig) => { if (child.exitCode === null && child.signalCode === null) child.kill(sig); };
for (const sig of signals) process.on(sig, forward);
child.on('error', (err) => { console.error(`inkweave: ${err.message}`); process.exit(1); });
child.on('exit', (code, sig) => {
  if (!sig) process.exit(code ?? 1);
  for (const s of signals) process.removeListener(s, forward);
  process.kill(process.pid, sig);
});
