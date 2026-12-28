#!/usr/bin/env node
// Downloads the openwakeword ONNX models into public/models so the browser can
// run wake word detection fully client-side (see src/wakeword.js).
// These are the .onnx assets of the openwakeword v0.5.1 GitHub release:
// https://github.com/dscripka/openWakeWord/releases

import { mkdir, writeFile, access } from "node:fs/promises";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const BASE = "https://github.com/dscripka/openWakeWord/releases/download/v0.5.1";

// Feature models (always required) + the wake word models loaded by src/wakeword.js.
const MODELS = [
  "melspectrogram.onnx",
  "embedding_model.onnx",
  "hey_jarvis_v0.1.onnx",
];

const outDir = join(dirname(fileURLToPath(import.meta.url)), "..", "public", "models");

async function exists(p) {
  try {
    await access(p);
    return true;
  } catch {
    return false;
  }
}

async function download(name) {
  const dest = join(outDir, name);
  if (await exists(dest)) {
    console.log(`- ${name} (already present)`);
    return;
  }
  process.stdout.write(`downloading ${name} ... `);
  const res = await fetch(`${BASE}/${name}`, { redirect: "follow" });
  if (!res.ok) {
    throw new Error(`failed to download ${BASE}/${name} (HTTP ${res.status})`);
  }
  const buf = Buffer.from(await res.arrayBuffer());
  await writeFile(dest, buf);
  console.log(`done (${(buf.length / 1024).toFixed(0)} KB)`);
}

await mkdir(outDir, { recursive: true });
for (const model of MODELS) {
  await download(model);
}
console.log(`wake word models saved to ${outDir}`);
