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
for (const sig of ['SIGINT', 'SIGTERM']) process.on(sig, () => child.kill(sig));
child.on('error', (err) => { console.error(`inkweave: ${err.message}`); process.exit(1); });
child.on('exit', (code, sig) => (sig ? process.kill(process.pid, sig) : process.exit(code ?? 1)));
