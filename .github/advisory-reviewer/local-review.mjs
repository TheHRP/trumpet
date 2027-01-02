#!/usr/bin/env node
import { spawn, spawnSync } from "node:child_process";
import {
  accessSync,
  constants as fsConstants,
  cpSync,
  existsSync,
  lstatSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  readlinkSync,
  realpathSync,
  rmSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { homedir, tmpdir } from "node:os";
import {
  delimiter,
  dirname,
  isAbsolute,
  join,
  relative,
  resolve,
  sep,
} from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import {
  buildPiArgs,
  buildReviewPrompt,
  displayPath,
  LOCAL_MAX_DIFF_BYTES,
  LOCAL_MAX_REVIEW_CHUNKS,
  LOCAL_MAX_STDOUT_BYTES,
  LOCAL_MERGED_REVIEW_LIMITS,
  LOCAL_MODEL_MAX_OUTPUT_TOKENS,
  LOCAL_REVIEW_CONCURRENCY,
  LOCAL_REVIEW_IDLE_TIMEOUT_MS,
  LOCAL_REVIEW_TIMEOUT_MS,
  MODEL,
  PI_VERSION,
  PINNED_PI_CLI,
  PONYTAIL_PROMPT_FILE,
  PONYTAIL_VERSION,
  prepareDiff,
  prepareDiffChunks,
  REVIEW_CONTRACT_FILE,
  RIVER_PILOT_MAX_DIFF_BYTES,
  RIVER_PILOT_MAX_REVIEW_CHUNKS,
  RIVER_PILOT_REVIEW_CONCURRENCY,
  withPinnedModelConfig,
} from "./review-config.mjs";
import {
  authEvidence,
  classifyParsedFailure,
  estimateCostUsd,
  parsePiJson,
  piAuthEvidence,
  sanitizeReviewText,
} from "./review-output.mjs";
import { aggregateReviewTexts } from "./review-aggregate.mjs";
import { changedPaths, openRiverPilot, RIVER_PILOT_EFFORT, snapshot } from "./river-pilot.mjs";

export { classifyParsedFailure };

const USAGE = `Usage:
  make review [BASE=<branch-or-commit>]
  node .github/advisory-reviewer/local-review.mjs [--base <branch-or-commit>]

BASE defaults to main. The review covers committed, staged and unstaged
changes to tracked files between BASE and the working tree.

The review runs in the River Pilot app, which must be open and signed in. The code
goes to River, which may keep it, and the reviewer's tools are not limited.
RIVER_PILOT_MODEL uses one model only. REVIEW_BACKEND=pi uses Pi with Ergo
instead, which is paid. Check every finding against the code before you act on
it. See docs/ADVISORY_REVIEW.md.`;

export class ReviewSetupError extends Error {
  constructor(message, hint, kind = "setup") {
    super(message);
    this.name = "ReviewSetupError";
    this.hint = hint;
    this.kind = kind;
  }
}

export function parseArgs(argv) {
  let base = "main";
  for (let index = 0; index < argv.length; index += 1) {
    const arg = argv[index];
    if (arg === "--help" || arg === "-h") return { base, help: true };
    if (arg === "--base") {
      index += 1;
      if (index >= argv.length || !argv[index].trim()) {
        throw new ReviewSetupError("--base needs a branch or commit");
      }
      base = argv[index];
      continue;
    }
    if (arg.startsWith("--base=")) {
      base = arg.slice("--base=".length);
      if (!base.trim()) throw new ReviewSetupError("--base needs a branch or commit");
      continue;
    }
    throw new ReviewSetupError(`unknown argument: ${arg}`, USAGE);
  }
  return { base, help: false };
}

function git(cwd, args) {
  return spawnSync("git", args, {
    cwd,
    encoding: "utf8",
    maxBuffer: 16 * 1024 * 1024,
  });
}

export function resolveBase(root, base) {
  const baseResult = git(root, ["rev-parse", "--verify", `${base}^{commit}`]);
  if (baseResult.status !== 0) {
    throw new ReviewSetupError(
      `base revision "${base}" was not found in this repository`,
      "Fetch it, or choose another base: make review BASE=<branch-or-commit>.",
    );
  }
  const baseCommit = baseResult.stdout.trim();
  const mergeResult = git(root, ["merge-base", baseCommit, "HEAD"]);
  if (mergeResult.status !== 0) {
    throw new ReviewSetupError(
      `could not find a merge base between "${base}" and HEAD`,
      "Choose a base that shares history with this branch: make review BASE=<branch-or-commit>.",
    );
  }
  return { baseCommit, mergeBase: mergeResult.stdout.trim() };
}

export function countUntracked(root) {
  const result = git(root, ["ls-files", "--others", "--exclude-standard", "-z"]);
  if (result.status !== 0 || !result.stdout) return 0;
  return result.stdout.split("\0").filter(Boolean).length;
}

/**
 * Snapshot the files a PR would contain: tracked files as they exist in the
 * working tree, with no untracked files. The reviewer reads this snapshot, not
 * a live checkout that could change during the run.
 */
export function copyTrackedWorktree(root, destination) {
  const result = git(root, ["ls-files", "-z"]);
  if (result.status !== 0) {
    throw new ReviewSetupError(
      "could not list tracked files for the review snapshot",
      (result.stderr || "").trim(),
    );
  }

  mkdirSync(destination, { recursive: true, mode: 0o700 });
  const symlinks = [];
  for (const relativeName of result.stdout.split("\0")) {
    if (!relativeName) continue;
    const source = join(root, relativeName);
    const target = join(destination, relativeName);
    let stat;
    try {
      stat = lstatSync(source);
    } catch (error) {
      if (error?.code === "ENOENT") continue; // deleted in the working tree
      throw error;
    }
    if (!stat.isFile() && !stat.isSymbolicLink()) continue; // e.g. submodule
    mkdirSync(dirname(target), { recursive: true, mode: 0o700 });
    if (stat.isSymbolicLink()) {
      const link = readlinkSync(source);
      if (isAbsolute(link)) continue;
      let type = "file";
      try {
        if (statSync(source).isDirectory()) type = "dir";
      } catch {
        // Keep the file default for a dangling link; validation removes it.
      }
      try {
        symlinkSync(link, target, type);
        symlinks.push(target);
      } catch {
        // Do not dereference-copy: the target may be outside the checkout.
      }
      continue;
    }
    cpSync(source, target, { force: true });
  }

  // path.resolve cannot see through symlinks followed by `..`. Validate the
  // finished snapshot with realpath so no link can reach the live checkout or
  // another host path.
  const snapshotRoot = realpathSync(destination);
  for (const linkPath of symlinks) {
    try {
      const resolved = realpathSync(linkPath);
      const rel = relative(snapshotRoot, resolved);
      if (rel === ".." || rel.startsWith(`..${sep}`) || isAbsolute(rel)) {
        rmSync(linkPath, { force: true });
      }
    } catch {
      rmSync(linkPath, { force: true });
    }
  }
}

function writeRawLocalDiff(root, mergeBase, destination) {
  // A PR contains the branch commits; a local review must also include what is
  // staged and what is still only in the working tree. Keep the layers in that
  // order so the reviewer sees the same work the user is about to publish.
  const layers = [
    ["branch", [mergeBase, "HEAD"]],
    ["staged", ["--cached", "HEAD"]],
    ["worktree", []],
  ];
  const chunks = [];
  for (const [name, args] of layers) {
    const file = `${destination}.${name}`;
    const result = git(root, [
      "-c", "diff.noprefix=false",
      "-c", "diff.mnemonicPrefix=false",
      "diff",
      "--no-color",
      "--no-ext-diff",
      `--output=${file}`,
      ...args,
    ]);
    if (result.status !== 0) {
      throw new ReviewSetupError(
        "git diff failed while preparing the review",
        (result.stderr || "").trim(),
      );
    }
    const data = readFileSync(file);
    if (data.length > 0) chunks.push(data);
  }

  const raw = `${destination}.raw`;
  const combined = [];
  for (const [index, chunk] of chunks.entries()) {
    if (index > 0) combined.push(Buffer.from("\n"));
    combined.push(chunk);
  }
  writeFileSync(raw, Buffer.concat(combined));
  return raw;
}

function emptyDiffError(untrackedCount) {
  return new ReviewSetupError(
    "there are no changes to review",
    untrackedCount > 0
      ? `Untracked files are not in the diff. Include them with: git add -N <paths> (or git add <paths>), then run make review again.`
      : "Commit, stage, or edit tracked files before running make review.",
  );
}

export function writeLocalDiff(root, mergeBase, destination, untrackedCount) {
  const raw = writeRawLocalDiff(root, mergeBase, destination);
  try {
    return prepareDiff(raw, destination);
  } catch (error) {
    if (!(error instanceof Error) || error.message !== "empty diff") throw error;
    throw emptyDiffError(untrackedCount);
  }
}

export function writeLocalDiffChunks(
  root,
  mergeBase,
  destination,
  untrackedCount,
  options,
) {
  const raw = writeRawLocalDiff(root, mergeBase, destination);
  try {
    return prepareDiffChunks(raw, destination, options);
  } catch (error) {
    if (!(error instanceof Error) || error.message !== "empty diff") throw error;
    throw emptyDiffError(untrackedCount);
  }
}

function isExecutable(path) {
  try {
    if (!statSync(path).isFile()) return false;
    if (process.platform !== "win32") accessSync(path, fsConstants.X_OK);
    return true;
  } catch {
    return false;
  }
}

function runtimeFor(candidate, env) {
  if (process.platform === "win32" && /\.(?:cmd|bat)$/i.test(candidate)) {
    return {
      command: env.ComSpec || "cmd.exe",
      args: ["/c", candidate],
      label: candidate,
    };
  }
  return { command: candidate, args: [], label: candidate };
}

export function resolvePiRuntime(env = process.env) {
  const explicit = env.PI_CLI?.trim();
  if (explicit) {
    const cli = resolve(explicit);
    if (!existsSync(cli)) {
      throw new ReviewSetupError(
        `PI_CLI does not exist: ${cli}`,
        "Point PI_CLI at Pi's dist/cli.js, or unset it to use the pinned install or `pi` on PATH.",
      );
    }
    return { command: process.execPath, args: [cli], label: cli };
  }

  if (existsSync(PINNED_PI_CLI)) {
    return {
      command: process.execPath,
      args: [PINNED_PI_CLI],
      label: `pinned Pi ${PI_VERSION}`,
    };
  }

  const executable = process.platform === "win32" ? "pi.exe" : "pi";
  for (const directory of (env.PATH || "").split(delimiter)) {
    if (!directory) continue;
    if (process.platform === "win32") {
      // npm installs pi.cmd and pi.bat on Windows, not necessarily pi.exe.
      for (const extension of [".exe", ".cmd", ".bat"]) {
        const candidate = join(directory, `pi${extension}`);
        if (isExecutable(candidate)) return runtimeFor(candidate, env);
      }
      continue;
    }
    const candidate = join(directory, executable);
    if (isExecutable(candidate)) {
      return runtimeFor(candidate, env);
    }
  }

  throw new ReviewSetupError(
    "Pi runtime not found",
    "Install Pi so `pi` is on PATH, or install the pinned reviewer runtime:\n  cd .github/advisory-reviewer && npm ci --ignore-scripts",
  );
}

function collectCredentialSecrets(value, key, secrets) {
  if (Array.isArray(value)) {
    for (const entry of value) collectCredentialSecrets(entry, key, secrets);
    return secrets;
  }
  if (!value || typeof value !== "object") return secrets;
  for (const [name, entry] of Object.entries(value)) {
    if (name === "env" && entry && typeof entry === "object") {
      for (const [envName, envValue] of Object.entries(entry)) {
        if (typeof envValue === "string" && envValue.length >= 8 &&
            /key|token|secret|password|credential/i.test(envName)) {
          secrets.push(envValue);
        }
      }
      continue;
    }
    if (typeof entry === "string") {
      if (entry.length >= 8 &&
          /key|token|secret|password|credential|access|refresh|authorization/i.test(name)) {
        secrets.push(entry);
      }
      continue;
    }
    collectCredentialSecrets(entry, name, secrets);
  }
  return secrets;
}

function defaultAgentDir() {
  return join(homedir(), ".pi", "agent");
}

export function prepareAgentDir(temp, env) {
  const sourceAgent = env.PI_CODING_AGENT_DIR?.trim()
    ? resolve(env.PI_CODING_AGENT_DIR)
    : defaultAgentDir();
  const agentDir = join(temp, "agent");
  mkdirSync(agentDir, { recursive: true, mode: 0o700 });

  const authSource = join(sourceAgent, "auth.json");
  const authDestination = join(agentDir, "auth.json");
  if (existsSync(authSource)) {
    // Read through a dotfile symlink and write a regular file. cpSync would
    // preserve the link and chmodSync would then change the real target.
    writeFileSync(authDestination, readFileSync(authSource), { mode: 0o600 });
  }

  const modelsSource = join(sourceAgent, "models.json");
  let existingModels = {};
  if (existsSync(modelsSource)) {
    try {
      existingModels = JSON.parse(readFileSync(modelsSource, "utf8"));
    } catch {
      throw new ReviewSetupError(
        `cannot parse ${modelsSource}`,
        "Fix the JSON or point PI_CODING_AGENT_DIR at a valid Pi agent directory.",
      );
    }
  }
  const secrets = [];
  if (existsSync(authSource)) {
    try {
      collectCredentialSecrets(
        JSON.parse(readFileSync(authSource, "utf8")),
        "",
        secrets,
      );
    } catch {
      // Pi reports malformed auth; the local runner still must not echo it.
    }
  }
  collectCredentialSecrets(existingModels, "", secrets);
  writeFileSync(
    join(agentDir, "models.json"),
    `${JSON.stringify(withPinnedModelConfig(existingModels, {
      maxTokens: LOCAL_MODEL_MAX_OUTPUT_TOKENS,
    }), null, 2)}\n`,
    { mode: 0o600 },
  );

  return { agentDir, sourceAgent, hasStoredAuth: existsSync(authSource), secrets };
}

/** Pi's saved credentials, for a reviewer that could read them from disk. */
function storedPiSecrets(env) {
  const agent = env.PI_CODING_AGENT_DIR?.trim() || defaultAgentDir();
  const secrets = [];
  for (const name of ["auth.json", "models.json"]) {
    try {
      collectCredentialSecrets(JSON.parse(readFileSync(join(agent, name), "utf8")), "", secrets);
    } catch {
      // Absent or malformed: there is nothing to look for.
    }
  }
  return secrets;
}

function secretValues(env, extra = []) {
  return [
    env.AWS_ACCESS_KEY_ID,
    env.AWS_SECRET_ACCESS_KEY,
    env.AWS_SESSION_TOKEN,
    env.AWS_SECURITY_TOKEN,
    env.AWS_BEARER_TOKEN_BEDROCK,
    env.ACTIONS_ID_TOKEN_REQUEST_TOKEN,
    env.GITHUB_TOKEN,
    ...extra,
  ]
    .filter((value) => typeof value === "string" && value.length >= 8)
    .sort((left, right) => right.length - left.length);
}

function redact(text, secrets) {
  let safe = text || "";
  for (const secret of secrets) safe = safe.split(secret).join("[redacted]");
  return safe.slice(-3000);
}

function killChild(child, signal = "SIGKILL") {
  if (!child?.pid) return;
  if (process.platform === "win32") {
    const result = spawnSync(
      "taskkill",
      ["/T", "/F", "/PID", String(child.pid)],
      { stdio: "ignore" },
    );
    if (result.status === 0) return;
  }
  try {
    if (process.platform !== "win32") process.kill(-child.pid, signal);
    else child.kill(signal);
  } catch {
    try {
      child.kill(signal);
    } catch {
      // Already gone.
    }
  }
}

/** Say how far Pi got, from event types only; never echo event contents. */
export function describePiProgress(stdout) {
  let answers = 0;
  let last;
  for (const line of (stdout || "").split("\n")) {
    let event;
    try {
      event = JSON.parse(line);
    } catch {
      continue; // blank, or cut off when Pi was stopped
    }
    if (typeof event?.type !== "string") continue;
    last = event.type;
    if (last === "message_end" && event.message?.role === "assistant") answers += 1;
  }
  if (!last) return "Pi sent no events.";
  return `Pi had received ${answers} model answer(s); its last event was ${last}` +
    `${last === "turn_start" ? " (waiting for the model)" : ""}.`;
}

export function runPiProcess({
  command, args, cwd, env, input, timeoutMs, idleTimeoutMs, maxStdoutBytes, onChild,
}) {
  return new Promise((resolvePromise, reject) => {
    const child = spawn(command, args, {
      cwd,
      env,
      stdio: [input === undefined ? "ignore" : "pipe", "pipe", "pipe"],
      detached: process.platform !== "win32",
    });
    onChild?.(child);
    child.stdin?.on("error", () => {}); // it may exit without reading
    child.stdin?.end(input);

    let stdout = "";
    let stdoutBytes = 0;
    let stderr = "";
    let timedOut = false;
    let stalled = false;
    let overflow = false;
    const stop = () => {
      clearTimeout(timer);
      clearTimeout(idleTimer);
      timedOut = true;
      killChild(child, "SIGTERM");
      setTimeout(() => killChild(child, "SIGKILL"), 5000).unref();
    };
    const timer = setTimeout(stop, timeoutMs);
    const idleTimer = setTimeout(() => {
      stalled = true;
      stop();
    }, idleTimeoutMs);

    child.stdout.setEncoding("utf8");
    child.stderr.setEncoding("utf8");
    child.stdout.on("data", (chunk) => {
      if (!timedOut) idleTimer.refresh();
      stdoutBytes += Buffer.byteLength(chunk, "utf8");
      if (stdoutBytes > maxStdoutBytes) {
        overflow = true;
        killChild(child);
        return;
      }
      stdout += chunk;
    });
    child.stderr.on("data", (chunk) => {
      stderr = (stderr + chunk).slice(-65_536);
    });
    child.on("error", (error) => {
      clearTimeout(timer);
      clearTimeout(idleTimer);
      onChild?.(null);
      reject(error);
    });
    child.on("close", (code, signal) => {
      clearTimeout(timer);
      clearTimeout(idleTimer);
      onChild?.(null);
      resolvePromise({ code, signal, stdout, stderr, timedOut, stalled, overflow });
    });
  });
}

function checkNodeVersion() {
  const [major, minor] = process.versions.node.split(".").map(Number);
  if (major < 22 || (major === 22 && minor < 19)) {
    throw new ReviewSetupError(
      `Node.js >=22.19.0 is required (found ${process.versions.node})`,
      "Install Node.js >=22.19.0 (for example with nvm), then re-run make review.",
    );
  }
}

function authHint(env) {
  const configured = env.PI_CODING_AGENT_DIR?.trim()
    ? resolve(env.PI_CODING_AGENT_DIR)
    : defaultAgentDir();
  return [
    "Pi could not authenticate to Amazon Bedrock.",
    `Check ${configured}/auth.json and your AWS environment (AWS_PROFILE, AWS_REGION, AWS credentials, or AWS_BEARER_TOKEN_BEDROCK).`,
    "Run `pi` and use /login amazon-bedrock if needed, and verify access to us.amazon.ergo-1.0.",
  ].join("\n");
}

function modelFailureHint() {
  return [
    "This model call produced no review. This is not an authentication diagnosis.",
    "Check the Pi/Bedrock error above for model access, quota, or service health, then re-run.",
    "Use KEEP_REVIEW_TEMP=1 make review to inspect Pi's raw JSON output.",
  ].join("\n");
}

function malformedHint() {
  return [
    "Pi returned incomplete or invalid output. This is not an authentication diagnosis.",
    "Re-run the review; if it repeats, use KEEP_REVIEW_TEMP=1 make review to inspect Pi's raw JSON output.",
  ].join("\n");
}

function limitHint(kind) {
  const what = kind === "context_limit"
    ? "the model's context window"
    : "the model's output-token/JSON-stream limit or the 20,000-character review cap";
  return [
    `The review exceeded ${what}. This is an oversized-review failure, not an authentication failure.`,
    "Re-run with a smaller change or a smaller chunk size in review-config.mjs (RIVER_PILOT_MAX_DIFF_BYTES, or LOCAL_MAX_DIFF_BYTES for Pi). RIVER_PILOT_MAX_REVIEW_CHUNKS, or LOCAL_MAX_REVIEW_CHUNKS for Pi, controls coverage, not chunk size; any hard limit is reported in Not checked.",
  ].join("\n");
}

/** Classify a Pi process result. Timeout wins even if stderr contains auth text. */
export function classifyPiRun(run) {
  if (run?.timedOut) return { kind: "timeout" };
  if (run?.overflow) return { kind: "output_limit" };
  const evidence = authEvidence(run?.stderr) || piAuthEvidence(run?.stdout);
  return evidence ? { kind: "auth", evidence } : { kind: "model_error" };
}

function riverMalformedHint() {
  return "River Pilot's reply did not follow the review format. Re-run the review; its thread in River Pilot, normally under Retired, has the whole reply.";
}

/** The checkout as it is now, without ignored files. */
function snapshotCheckout(root) {
  const read = (...args) => {
    const result = git(root, args);
    if (result.status !== 0) {
      throw new ReviewSetupError("could not list the files of your checkout to watch them for changes", (result.stderr || "").trim());
    }
    return result.stdout;
  };
  const names = read("ls-files", "-z", "--cached", "--others", "--exclude-standard");
  const files = snapshot(root, names.split("\0").filter(Boolean));
  // Git tracks nothing under .git, so these cannot be names of files above.
  files.set(".git/HEAD", read("rev-parse", "HEAD", "--symbolic-full-name", "HEAD"));
  files.set(".git/index", read("ls-files", "--stage", "-v", "-z")); // -v shows flags such as assume-unchanged
  return files;
}

export async function main(argv = process.argv.slice(2), env = process.env) {
  let temp;
  let agentTemp;
  let river = null;
  const activeChildren = new Set();
  const cleanup = () => {
    for (const directory of [temp, agentTemp]) {
      if (!directory) continue;
      try {
        // A Pi that was just killed can still finish one write, so retry.
        rmSync(directory, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 });
      } catch {
        console.error(
          `warning: could not remove temporary review directory ${directory}; delete it manually.`,
        );
      }
    }
  };
  const signalNumbers = { SIGINT: 2, SIGTERM: 15, SIGHUP: 1 };
  let interrupted = false;
  // The files that changed since a River Pilot review began, or null.
  let changes = () => null;
  const signalHandlers = Object.entries(signalNumbers).map(([signal, number]) => {
    const handler = () => {
      for (const child of activeChildren) killChild(child);
      const end = () => {
        const changed = changes();
        if (changed) console.error(`\nmake review: ${changed}`);
        cleanup();
        process.exit(128 + number);
      };
      if (interrupted) river.warnLeft(); // a second Ctrl-C does not wait
      if (!river || interrupted) return end();
      interrupted = true;
      river.abort();
      river.settled().then(end);
    };
    process.on(signal, handler);
    return [signal, handler];
  });

  try {
    const { base, help } = parseArgs(argv);
    if (help) {
      console.log(USAGE);
      return 0;
    }
    checkNodeVersion();
    const backend = env.REVIEW_BACKEND?.trim() || "river-pilot";
    if (backend !== "pi" && backend !== "river-pilot") {
      throw new ReviewSetupError(
        `unknown REVIEW_BACKEND: ${backend}`,
        "Use pi for Ergo, which is paid, or leave it unset for River Pilot.",
      );
    }
    const limits = backend === "pi"
      ? {
          maxBytes: LOCAL_MAX_DIFF_BYTES,
          maxChunks: LOCAL_MAX_REVIEW_CHUNKS,
          concurrency: LOCAL_REVIEW_CONCURRENCY,
        }
      : {
          maxBytes: RIVER_PILOT_MAX_DIFF_BYTES,
          maxChunks: RIVER_PILOT_MAX_REVIEW_CHUNKS,
          concurrency: RIVER_PILOT_REVIEW_CONCURRENCY,
        };

    const rootResult = git(process.cwd(), ["rev-parse", "--show-toplevel"]);
    if (rootResult.status !== 0) {
      throw new ReviewSetupError(
        "not inside a git checkout",
        "Run make review from the Trumpet repository.",
      );
    }
    const root = rootResult.stdout.trim();

    for (const path of [PONYTAIL_PROMPT_FILE, REVIEW_CONTRACT_FILE]) {
      if (!existsSync(path)) {
        throw new ReviewSetupError(`vendored reviewer asset is missing: ${path}`);
      }
    }

    const { mergeBase } = resolveBase(root, base);
    temp = mkdtempSync(join(tmpdir(), "trumpet-review-"));

    // Taken before the copies, so that they cannot be older than it.
    const checkout = backend === "river-pilot" ? snapshotCheckout(root) : new Map();
    const unseen = [...checkout].filter(([, state]) => typeof state === "symbol");
    if (unseen.length > 0) {
      throw new ReviewSetupError(
        `cannot watch these files of your checkout for changes: ${unseen.map(([name]) => displayPath(name)).join(", ")}`,
        "Make them readable, with names in valid UTF-8, or move them away.",
      );
    }

    const untrackedCount = countUntracked(root);
    const diffFile = join(temp, "change.diff");
    const prepared = writeLocalDiffChunks(
      root,
      mergeBase,
      diffFile,
      untrackedCount,
      limits,
    );

    const headDir = join(temp, "head");
    copyTrackedWorktree(root, headDir);

    const baseDir = join(temp, "base");
    mkdirSync(baseDir, { mode: 0o700 });
    const archiveFile = join(temp, "base.tar");
    const archive = git(root, [
      "archive",
      "--format=tar",
      `--output=${archiveFile}`,
      mergeBase,
    ]);
    if (archive.status !== 0) {
      throw new ReviewSetupError(
        "could not create the base checkout for the reviewer",
        (archive.stderr || "").trim(),
      );
    }
    const extract = spawnSync("tar", ["-xf", archiveFile, "-C", baseDir], {
      encoding: "utf8",
    });
    if (extract.error?.code === "ENOENT") {
      throw new ReviewSetupError("tar is required to prepare the base checkout");
    }
    if (extract.status !== 0) {
      throw new ReviewSetupError(
        "could not unpack the base checkout for the reviewer",
        (extract.stderr || "").trim(),
      );
    }

    let runtime;
    let agentDir;
    let secrets;
    const baseLine = `review base: ${base} (merge-base ${mergeBase.slice(0, 12)})`;
    if (backend === "river-pilot") {
      if (git(temp, ["rev-parse", "--git-dir"]).status === 0) {
        throw new ReviewSetupError(
          `the temporary folder ${temp} is inside a git checkout`,
          "Point TMPDIR outside every checkout: this reviewer must not be able to reach one from its copy.",
        );
      }
      secrets = secretValues(env, storedPiSecrets(env));
      river = await openRiverPilot({
        env,
        temp,
        activeChildren,
        // Without control characters too, since a model may have written the text.
        redact: (text) => redact(text, secrets).split("\n").map(displayPath).join("\n"),
      });
      console.error(baseLine);
      console.error(`review runtime: River Pilot, ${river.cli}`);
      console.error(
        `review model: ${river.model}, effort ${RIVER_PILOT_EFFORT}, Ponytail ${PONYTAIL_VERSION}` +
          `${river.secondModel ? `; ${river.secondModel} for a chunk it does not finish` : ""}`,
      );
      console.error(`review threads: "${river.runTitle} chunk ...", under Retired in River Pilot afterwards`);
      console.error("warning: the code goes to River, which may keep it, and this reviewer's tools are not limited: it is only asked to read and search.");
    } else {
      runtime = resolvePiRuntime(env);
      agentTemp = mkdtempSync(join(tmpdir(), "trumpet-review-agent-"));
      const agent = prepareAgentDir(agentTemp, env);
      agentDir = agent.agentDir;
      secrets = secretValues(env, agent.secrets);
      console.error(baseLine);
      console.error(`review runtime: ${runtime.label}`);
      console.error(`review auth: ${agent.sourceAgent}${agent.hasStoredAuth ? "/auth.json" : " (ambient credentials)"}`);
      console.error(`review model: ${MODEL}, Ponytail ${PONYTAIL_VERSION}, read/search-only tools`);
    }
    const malformed = river ? riverMalformedHint : malformedHint;
    if (prepared.chunks.length > 1) {
      console.error(
        `review chunks: ${prepared.chunks.length} model call(s) of at most ${limits.maxBytes / 1024} KiB each, ${limits.concurrency > 1 ? `up to ${limits.concurrency} at once` : "one at a time"}.`,
      );
    }
    if (prepared.hardLimited) {
      const omittedFiles = prepared.omittedFiles.slice(0, 10).join(", ");
      console.error(
        `note: the diff needs ${prepared.totalChunks} chunks; the hard limit is ${limits.maxChunks}. ` +
          `${prepared.omittedChunks} chunk(s) are not reviewed` +
          `${omittedFiles ? `: ${omittedFiles}${prepared.omittedFiles.length > 10 ? ", ..." : ""}` : ""}.`,
      );
    }
    if (untrackedCount > 0) {
      console.error(
        `note: ${untrackedCount} untracked file(s) are not in the diff. Include them with: git add -N <paths>`,
      );
    }
    console.error(`running local review (this can take a few minutes${river ? " per chunk" : ""})...\n`);

    const started = Date.now();
    // Both are indexed by chunk, so the output order never depends on timing.
    const reviews = [];
    const failures = [];
    const gaps = [];
    if (prepared.hardLimited) {
      gaps.push(
        `the ${limits.maxChunks}-chunk review limit was reached; ${prepared.omittedChunks} later chunk(s)` +
          `${prepared.omittedFiles.length > 0 ? ` with unreviewed content in ${prepared.omittedFiles.slice(0, 20).join(", ")}` : ""}` +
          " were not reviewed.",
      );
    }
    let estimatedCostUsd = 0;

    const reviewWithPi = async (chunk, prompt, chunkLabel) => {
      const args = buildPiArgs({ agentDir, prompt });

      let run;
      let child;
      try {
        run = await runPiProcess({
          command: runtime.command,
          args: [...runtime.args, ...args],
          cwd: headDir,
          env,
          timeoutMs: LOCAL_REVIEW_TIMEOUT_MS,
          idleTimeoutMs: LOCAL_REVIEW_IDLE_TIMEOUT_MS,
          maxStdoutBytes: LOCAL_MAX_STDOUT_BYTES,
          onChild: (spawned) => {
            if (spawned) activeChildren.add(child = spawned);
            else activeChildren.delete(child);
          },
        });
      } catch (error) {
        throw new ReviewSetupError(
          `Pi runtime could not be started: ${error instanceof Error ? error.message : String(error)}`,
          "Check PI_CLI or the pinned runtime. This is a runtime startup failure, not an authentication diagnosis.",
          "runtime",
        );
      }

      const failure = classifyPiRun(run);
      if (env.KEEP_REVIEW_TEMP === "1" && temp) {
        const suffix = chunk.count > 1 ? `.${chunk.index + 1}` : "";
        writeFileSync(join(temp, `pi-stdout${suffix}.jsonl`), run.stdout || "", { mode: 0o600 });
        writeFileSync(join(temp, `pi-stderr${suffix}.txt`), run.stderr || "", { mode: 0o600 });
      }
      if (failure.kind === "timeout") {
        throw new ReviewSetupError(
          (run.stalled
            ? `Pi was stopped after sending no event for ${LOCAL_REVIEW_IDLE_TIMEOUT_MS / 60_000} minutes${chunkLabel}. `
            : `Pi review timed out after ${LOCAL_REVIEW_TIMEOUT_MS / 60_000} minutes${chunkLabel}. `) +
            describePiProgress(run.stdout),
          run.stalled
            ? "This model call produced no review. Either the request died or the model was thinking for unusually long; re-run, and if it repeats raise LOCAL_REVIEW_IDLE_TIMEOUT_MS in review-config.mjs."
            : "This model call produced no review. Pi was still sending events; re-run with a smaller diff or a larger LOCAL_REVIEW_TIMEOUT_MS in review-config.mjs.",
          "timeout",
        );
      }
      if (failure.kind === "output_limit") {
        throw new ReviewSetupError(
          `Pi produced more output than the local runner allows${chunkLabel}`,
          limitHint("output_limit"),
          "output_limit",
        );
      }
      if (run.code !== 0) {
        const detail = redact(run.stderr || run.stdout, secrets);
        const status = run.code === null ? `signal ${run.signal}` : `status ${run.code}`;
        if (failure.kind === "auth") {
          throw new ReviewSetupError(
            `Pi could not authenticate to Amazon Bedrock${chunkLabel}`,
            `${detail ? `${detail}\n\n` : ""}${authHint(env)}`,
            "auth",
          );
        }
        throw new ReviewSetupError(
          `Pi exited with ${status}${chunkLabel}; the review model/runtime failed`,
          `${detail ? `${detail}\n\n` : ""}${modelFailureHint()}`,
          "model_error",
        );
      }

      const parsed = parsePiJson(run.stdout);
      if (!parsed.ok) {
        const detail = redact(parsed.detail || "", secrets);
        const stderr = redact(run.stderr, secrets);
        const classified = classifyParsedFailure(parsed, run.stderr);
        if (classified.kind === "auth") {
          throw new ReviewSetupError(
            `Pi could not authenticate to Amazon Bedrock${chunkLabel}`,
            [detail, stderr, authHint(env)].filter(Boolean).join("\n"),
            "auth",
          );
        }
        if (classified.kind === "context_limit" || classified.kind === "output_limit") {
          throw new ReviewSetupError(
            `The review hit ${classified.kind === "context_limit" ? "the model's context window" : "the model's output limit"}${chunkLabel}`,
            [detail, stderr, limitHint(classified.kind)].filter(Boolean).join("\n"),
            classified.kind,
          );
        }
        if (classified.kind === "model_error") {
          throw new ReviewSetupError(
            `The review model/service could not complete the review${chunkLabel}`,
            [detail, stderr, modelFailureHint()].filter(Boolean).join("\n"),
            "model_error",
          );
        }
        throw new ReviewSetupError(
          `Pi did not produce a usable review (malformed: ${parsed.detail || "invalid output"})${chunkLabel}`,
          [detail, stderr, malformedHint()].filter(Boolean).join("\n"),
          "malformed",
        );
      }
      return parsed;
    };

    const reviewOnce = async (chunk, model, attempt, chunkStarted) => {
      const chunkLabel = chunk.count > 1
        ? ` (chunk ${chunk.index + 1}/${chunk.count})`
        : "";
      const prompt = buildReviewPrompt({
        headDir,
        baseDir,
        diffFile: chunk.file,
        diffTruncated: chunk.truncated,
        local: true,
        untrackedCount,
        chunk,
      });
      const parsed = river
        ? { text: await river.review({ chunk, prompt, cwd: headDir, label: chunkLabel, model, attempt }) }
        : await reviewWithPi(chunk, prompt, chunkLabel);

      const sanitized = sanitizeReviewText(parsed.text, secrets);
      if (!sanitized.ok) {
        const kind = sanitized.reason === "output_limit" ? "output_limit" : sanitized.reason;
        throw new ReviewSetupError(
          `review output was rejected (${sanitized.reason}: ${sanitized.detail})${chunkLabel}`,
          kind === "output_limit" ? limitHint("output_limit") : malformed(),
          kind,
        );
      }

      // Merging rejects all reviews when one cannot be parsed, so find that out
      // here, where it costs only this chunk.
      const mergeable = aggregateReviewTexts([sanitized.text]);
      if (!mergeable.ok) {
        throw new ReviewSetupError(
          `review output was rejected (${mergeable.reason}: ${mergeable.detail})${chunkLabel}`,
          malformed(),
          mergeable.reason,
        );
      }

      const costUsd = estimateCostUsd(parsed.usage);
      estimatedCostUsd += costUsd;
      reviews[chunk.index] = { text: sanitized.text, chunk: chunk.index, model };
      if (chunk.count > 1) {
        console.error(
          `finished chunk ${chunk.index + 1}/${chunk.count} in ` +
            `${((Date.now() - chunkStarted) / 1000).toFixed(1)}s` +
            (river ? ` by ${model}` : `, $${costUsd.toFixed(4)}`),
        );
      }
    };

    const reviewChunk = async (chunk) => {
      const chunkStarted = Date.now();
      if (chunk.count > 1) {
        console.error(`reviewing chunk ${chunk.index + 1}/${chunk.count}${chunk.files.length > 0 ? `: ${chunk.files.join(", ")}` : ""}`);
      }
      let model = river?.model;
      let appFailed = false;
      for (let attempt = 1; ; attempt += 1) {
        try {
          return await reviewOnce(chunk, model, attempt, chunkStarted);
        } catch (error) {
          if (!river || fatal || interrupted) throw error;
          if (error.kind === "runtime" && !appFailed) {
            // The app can miss one answer, for example while the computer sleeps.
            appFailed = true;
          } else if (["timeout", "malformed"].includes(error.kind) && river.secondModel && model !== river.secondModel) {
            model = river.secondModel;
          } else {
            throw error;
          }
          console.error(`${error.message}; reviewing it once more with ${model}`);
        }
      }
    };

    // A failed chunk costs only itself. Anything that is not a plain review
    // failure, and credential material in a review, stops the whole run.
    let fatal = null;
    const queue = [...prepared.chunks];
    if (river) {
      const copy = snapshot(temp);
      changes = () => {
        const compare = (what, before, now) => {
          try {
            return changedPaths(before, now()).map((name) => `${what}: ${displayPath(name)}`);
          } catch {
            return [`${what}: it cannot be read any more`];
          }
        };
        const changed = [
          ...compare("your checkout", checkout, () => snapshotCheckout(root)),
          ...compare("review copy", copy, () => snapshot(temp)),
        ];
        return changed.length === 0 ? null
          : `files changed while River Pilot was reviewing:\n  ${changed.slice(0, 20).join("\n  ")}` +
            `${changed.length > 20 ? `\n  and ${changed.length - 20} more` : ""}`;
      };
    }
    const worker = async () => {
      while (!fatal && queue.length > 0) {
        const chunk = queue.shift();
        try {
          await reviewChunk(chunk);
        } catch (error) {
          if (fatal || interrupted) return;
          if (!(error instanceof ReviewSetupError) || error.kind === "credential_guard") {
            fatal = error;
            river?.abort();
            for (const child of activeChildren) killChild(child);
            return;
          }
          failures[chunk.index] = { chunk, error };
          if (error.kind === "auth" || error.kind === "runtime") {
            // Every chunk shares the login and the runtime, so start no more.
            // The running ones may still finish.
            for (const waiting of queue.splice(0)) {
              failures[waiting.index] = { chunk: waiting, error };
            }
          }
          if (chunk.count > 1) {
            console.error([error.message, error.hint].filter(Boolean).join("\n"));
          }
        }
      }
    };
    await Promise.all(Array.from({ length: limits.concurrency }, worker));
    if (interrupted) await new Promise(() => {}); // the signal handler ends the run
    // Checked first: what the reviewers changed matters more than any review.
    const changed = changes();
    if (changed) {
      throw new ReviewSetupError(
        changed,
        "No review is printed: it may describe changed code. A change in your checkout is the reviewer's unless you or another program made it; look at it before you go on. Nothing was undone.",
        "changed",
      );
    }
    if (fatal) throw fatal;

    // flat() drops the holes left by chunks with no entry.
    const completed = reviews.flat();
    const failed = failures.flat();
    if (completed.length === 0) throw failed[0].error;
    const aggregated = aggregateReviewTexts(completed, {
      ...LOCAL_MERGED_REVIEW_LIMITS,
      gaps: gaps.concat(failed.map(({ chunk, error }) => {
        // Bound the names so they cannot fill the review; stderr has them all.
        const names = chunk.files.join(", ");
        const max = Math.floor(16_000 / failed.length);
        return `chunk ${chunk.index + 1} of ${chunk.count} failed (${error.kind}) and was not reviewed` +
          `${names ? `: ${names.length > max ? `${names.slice(0, max)}...` : names}` : ""}.`;
      })),
      hardLimited: prepared.hardLimited || failed.length > 0,
    });
    if (!aggregated.ok) {
      const kind = aggregated.reason === "output_limit" ? "output_limit" : "malformed";
      throw new ReviewSetupError(
        `could not aggregate chunk reviews (${aggregated.detail})`,
        kind === "output_limit" ? limitHint("output_limit") : malformed(),
        kind,
      );
    }
    const sanitized = sanitizeReviewText(aggregated.text, secrets, LOCAL_MERGED_REVIEW_LIMITS);
    if (!sanitized.ok) {
      throw new ReviewSetupError(
        `aggregated review output was rejected (${sanitized.reason}: ${sanitized.detail})`,
        sanitized.reason === "output_limit" ? limitHint("output_limit") : malformed(),
        sanitized.reason,
      );
    }

    const durationMs = Date.now() - started;
    console.log(sanitized.text);
    if (river) {
      const reviewers = Map.groupBy(completed, (review) => review.model);
      const models = [...reviewers].map(([model, done]) =>
        `${model} (chunk ${done.map((review) => review.chunk + 1).join(", ")})`);
      console.log(
        `\nReviewer: River Pilot, effort ${RIVER_PILOT_EFFORT}, model ${models.join("; model ")}. ` +
          "Cost: not available; River Pilot does not report one.",
      );
    }
    console.error(
      `\nreview completed in ${(durationMs / 1000).toFixed(1)}s ` +
        `across ${completed.length} of ${prepared.chunks.length} chunk(s), ` +
        (river ? "model cost not available." : `estimated model cost $${estimatedCostUsd.toFixed(4)}.`) +
        `${failed.length > 0 ? ` Partial review: chunk(s) ${failed.map(({ chunk }) => chunk.index + 1).join(", ")} failed.` : ""}`,
    );
    return 0;
  } catch (error) {
    const setupError = error instanceof ReviewSetupError
      ? error
      : new ReviewSetupError(
          error instanceof Error ? error.message : String(error),
        );
    console.error(`\nmake review: ${setupError.message}`);
    if (setupError.hint) console.error(setupError.hint);
    console.error("This is a local review setup/infrastructure failure, not a code finding.");
    return 1;
  } finally {
    for (const [signal, handler] of signalHandlers) {
      process.off(signal, handler);
    }
    const keep = env.KEEP_REVIEW_TEMP === "1";
    if (keep) {
      if (temp) console.error(`review files kept in ${temp}.`);
      if (agentTemp) {
        console.error(
          `agent credentials kept in ${agentTemp}; delete it when done.`,
        );
      }
    } else {
      cleanup();
    }
  }
}

const invokedDirectly = process.argv[1] &&
  pathToFileURL(resolve(process.argv[1])).href === import.meta.url;
if (invokedDirectly) {
  process.exitCode = await main();
}
